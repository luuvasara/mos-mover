// Package mover moves files from one MOS pool to another. It works on the
// disks' own mounts, never through a merged folder.
package mover

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

// StateDir is the folder the mover keeps on a source disk while it works.
const StateDir = ".mos-mover"

// Move is one line of the page: a folder that goes from one pool to another.
type Move struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Folder string `json:"folder"`
	// MinAge keeps files that changed less than this many hours ago.
	MinAge int `json:"min_age_hours"`
	// Start keeps everything until the source pool is this full.
	Start int `json:"start_percent"`
	// Stop ends moving once the source pool is down to this; 0 moves all.
	Stop    int      `json:"stop_percent"`
	Exclude []string `json:"exclude"`
}

// Schedule is when cron starts a run.
type Schedule struct {
	Enabled bool   `json:"enabled"`
	Cron    string `json:"cron"`
}

// AfterRun is the administrator's command for the end of a run.
type AfterRun struct {
	Enabled bool `json:"enabled"`
	// Command is a program with its full path and its arguments, split at
	// blanks. No shell reads it.
	Command string `json:"command"`
	Minutes int    `json:"limit_minutes"`
	// Problems also runs it when a file failed; Empty also when nothing moved.
	Problems bool `json:"also_after_problems"`
	Empty    bool `json:"also_when_nothing_moved"`
}

// defaultMinutes is the time limit of the command.
const defaultMinutes, maxMinutes = 240, 2880

// shellSigns mean something to a shell, which does not read the command.
const shellSigns = ";&|<>()$`\\\"'*?[]{}~#\n\r"

func (a AfterRun) check() error {
	if !a.Enabled {
		return nil
	}
	f := strings.Fields(a.Command)
	switch {
	case len(f) == 0:
		return errors.New("the command after a run is switched on but empty; give one, ex. /usr/local/bin/mos-snapraid slow sync, or switch it off")
	case strings.ContainsAny(a.Command, shellSigns):
		return errors.New("the command after a run is started without a shell, so quotes, ;, |, >, $, * and the like would reach the program as they are; put such a line into a script and start it with bash, ex. /bin/bash /boot/optional/scripts/after-mover.sh")
	case !filepath.IsAbs(f[0]):
		return fmt.Errorf("the command after a run must start with the full path of a program, ex. /usr/local/bin/mos-snapraid, not %q: scheduled runs have a short search path", f[0])
	case a.Minutes < 1 || a.Minutes > maxMinutes:
		return fmt.Errorf("the time limit of the command after a run must be 1 to %d minutes, ex. %d", maxMinutes, defaultMinutes)
	}
	return nil
}

// Settings are the plugin's settings.json.
type Settings struct {
	Moves []Move `json:"moves"`
	// KeepFree is left free on every target disk.
	KeepFree   int      `json:"keep_free_gib"`
	SkipParity bool     `json:"skip_during_parity_check"`
	Notify     bool     `json:"notify_moved"`
	Schedule   Schedule `json:"schedule"`
	After      AfterRun `json:"after_run"`
}

// DefaultSettings move nothing: there is no move until the user adds one.
func DefaultSettings() Settings {
	return Settings{Moves: []Move{}, KeepFree: 5, SkipParity: true, Schedule: Schedule{Cron: "40 3 * * *"}, After: AfterRun{Minutes: defaultMinutes}}
}

// ReadSettings reads and checks the settings; a missing file means the defaults.
func ReadSettings(file string) (Settings, error) {
	s := DefaultSettings()
	b, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	} else if err != nil {
		return s, err
	}
	d := json.NewDecoder(bytes.NewReader(b))
	// A misspelled rule, such as an age, must not be passed over.
	d.DisallowUnknownFields()
	if err := d.Decode(&s); err != nil {
		return s, fmt.Errorf("%s cannot be used, so nothing moves: %w. Save the settings again on the Mover page", file, err)
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return s, fmt.Errorf("%s cannot be used, so nothing moves: there is something after the settings. Save the settings again on the Mover page", file)
	}
	return s, s.Check()
}

var poolName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_. -]*$`)

// overlap says that two places are the same folder, or one is inside the other.
func overlap(poolA, a, poolB, b string) bool {
	return poolA == poolB && (a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/"))
}

// Check refuses settings that could move something the user did not mean.
func (s Settings) Check() error {
	if s.KeepFree < 0 || s.KeepFree > 1<<20 {
		return errors.New("keep free must be a number of GiB from 0 up, ex. 5: that much stays free on each target disk")
	}
	if err := s.After.check(); err != nil {
		return err
	}
	for i, m := range s.Moves {
		bad := func(format string, a ...any) error {
			return fmt.Errorf("move %d: "+format, append([]any{i + 1}, a...)...)
		}
		switch {
		case !poolName.MatchString(m.From) || !poolName.MatchString(m.To):
			return bad("choose a pool to move from and one to move to, ex. from fast to slow")
		case m.From == m.To:
			return bad("from and to are both %s; choose two different pools, ex. from a fast pool to a slow one", m.From)
		case m.Folder == "" || m.Folder == "." || filepath.IsAbs(m.Folder) || filepath.Clean(m.Folder) != m.Folder || m.Folder == ".." || strings.HasPrefix(m.Folder, "../"):
			return bad("folder %q is not usable; give a folder inside the pool without a leading or trailing slash, ex. media or media/films. A whole pool cannot be moved, as it may hold the system's own folders", m.Folder)
		case strings.Contains("/"+m.Folder, "/"+StateDir) || strings.Contains("/"+m.Folder, "/"+tmpPrefix):
			return bad("folder %q is the mover's own", m.Folder)
		case m.MinAge < 0 || m.MinAge > 1<<20:
			return bad("minimum age must be 0 or more hours, ex. 24")
		case m.Start < 0 || m.Start > 100 || m.Stop < 0 || m.Stop > 100:
			return bad("the percentages must be 0 to 100, ex. start at 80, stop at 50")
		}
		for _, pat := range m.Exclude {
			if _, err := path.Match(pat, ""); err != nil {
				return bad("exclude pattern %q cannot be read (%v); ex. media/incomplete or media/*.part", pat, err)
			}
		}
		for j, n := range s.Moves {
			if i == j {
				continue
			}
			if overlap(m.From, m.Folder, n.From, n.Folder) {
				return bad("it and move %d take files from the same place (%s on %s); keep one of them", j+1, m.Folder, m.From)
			}
			if overlap(m.From, m.Folder, n.To, n.Folder) {
				return bad("move %d puts files where this one takes them away (%s on %s), so they would go round; remove one of them", j+1, m.Folder, m.From)
			}
		}
	}
	return nil
}

// Hash identifies what would move, so that a run can require that this was
// shown as a plan first.
func (s Settings) Hash() string {
	b, _ := json.Marshal(struct {
		M []Move
		K int
	}{s.Moves, s.KeepFree}) // plain values: cannot fail
	return fmt.Sprintf("%x", sha256.Sum256(b))
}
