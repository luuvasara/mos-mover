package mover

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// marker makes a command that appends its arguments to a file in the lab.
func marker(l *lab, end string) (command, file string) {
	file = l.p("ran")
	l.write("hook.sh", "#!/bin/sh\necho \"$#:$*\" >>"+file+"\necho said; "+end+"\n")
	l.must(os.Chmod(l.p("hook.sh"), 0o755))
	return l.p("hook.sh") + " slow sync", file
}

func TestCommandAfterARun(t *testing.T) {
	for _, c := range []struct {
		name     string
		set      AfterRun
		content  bool // something to move
		conflict bool
		fail     bool
		ran      bool
	}{
		{"off", AfterRun{Enabled: false}, true, false, false, false},
		{"moved", AfterRun{Enabled: true}, true, false, false, true},
		{"nothing", AfterRun{Enabled: true}, false, false, false, false},
		{"nothing, chosen", AfterRun{Enabled: true, Empty: true}, false, false, false, true},
		{"failed", AfterRun{Enabled: true}, true, false, true, false},
		{"failed, chosen", AfterRun{Enabled: true, Problems: true}, true, false, true, true},
		// a file present twice is a finding, not a failure
		{"conflict", AfterRun{Enabled: true}, true, true, false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := newLab(t)
			l.mkdir(fast)
			if c.content {
				l.write(fast+"f", "x")
			}
			if c.conflict {
				l.write(fast+"g", "x")
				l.write(disk1+"g", "y")
			}
			file := ""
			c.set.Command, file = marker(l, "exit 0")
			c.set.Minutes = 1
			l.o.Settings.After = c.set
			if c.fail { // one of two files fails, the other moves
				l.write(fast+"e", "x")
			}
			failed := false
			s := l.move(func(step string) error {
				if c.fail && step == "copied" && !failed {
					failed = true
					return errors.New("the disk broke")
				}
				return nil
			})
			if c.fail != (len(s.Failed) == 1) {
				t.Fatalf("%+v", s)
			}
			b, _ := os.ReadFile(file)
			if got := string(b) == "2:slow sync\n"; got != c.ran || (s.After != nil) != c.ran {
				t.Errorf("ran %v (%q), want %v: %+v", got, b, c.ran, s)
			}
			if c.ran && (s.After.Code != 0 || s.After.Error != "" || s.After.Output != "said\n") {
				t.Errorf("%+v", s.After)
			}
		})
	}
}

// An interrupted run never got to its command. A later run whose recovery
// finishes the move runs it, though it moves nothing itself.
func TestCommandAfterARecoveredMove(t *testing.T) {
	for _, c := range []struct {
		name, at string
		noTmp    bool // cut after the temporary name went, before the record did
		ran      bool
	}{
		{"finished", "removed0", false, true},
		{"finished, record left", "removed", true, true},
		{"undone", "copied", false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := newLab(t)
			l.write(fast+"f", "x")
			l.move(func(step string) error {
				if step == c.at {
					return errKilled
				}
				return nil
			})
			if c.noTmp {
				tmps, err := filepath.Glob(l.p(disk1 + tmpPrefix + "*"))
				l.must(err)
				more, err := filepath.Glob(l.p(disk2 + tmpPrefix + "*"))
				l.must(err)
				if tmps = append(tmps, more...); len(tmps) != 1 {
					t.Fatalf("temporary names: %v", tmps)
				}
				l.must(os.Remove(tmps[0]))
			}
			l.o.Settings.Moves[0].Exclude = []string{"media/f"} // nothing left to plan
			command, file := marker(l, "exit 0")
			l.o.Settings.After = AfterRun{Enabled: true, Command: command, Minutes: 1}
			s := l.move(nil)
			if s.Moved != 0 || len(s.Failed) != 0 {
				t.Fatalf("%+v", s)
			}
			_, err := os.Stat(file)
			if ran := err == nil; ran != c.ran || (s.After != nil) != c.ran {
				t.Errorf("ran %v, want %v: %+v", ran, c.ran, s)
			}
			l.noLeftovers()
		})
	}
}

func TestCommandResultIsKept(t *testing.T) {
	l := newLab(t)
	l.write(fast+"f", "x")
	l.o.Settings.After = AfterRun{Enabled: true, Minutes: 1}
	l.o.Settings.After.Command, _ = marker(l, "echo broken >&2; exit 3")
	l.move(nil)
	st, err := l.rt.Status()
	l.must(err)
	a := st.Summary.After
	if a == nil || a.Code != 3 || a.Running || !strings.Contains(a.Output, "broken") || a.Error == "" {
		t.Fatalf("%+v", a)
	}
}

func TestCommandTimeLimit(t *testing.T) {
	killWait = time.Second
	defer func() { killWait = 10 * time.Second }()
	l := newLab(t)
	// a child that would go on: it must end with the command
	command, _ := marker(l, "trap '' TERM; (sleep 2; touch "+l.p("late")+") & sleep 30")
	start := time.Now()
	res := runCommand(context.Background(), command, 500*time.Millisecond)
	if res.Code != -1 || !strings.Contains(res.Error, "time limit") || time.Since(start) > 10*time.Second {
		t.Fatalf("%+v", res)
	}
	time.Sleep(2500 * time.Millisecond)
	l.gone("late")
}

// No shell reads the command, so shell signs are refused when it is saved.
func TestCommandSettings(t *testing.T) {
	for command, say := range map[string]string{
		"":                       "empty",
		"snapraid sync":          "full path",
		"/bin/a; /bin/b":         "without a shell",
		"/bin/a $(reboot)":       "without a shell",
		"/bin/a 'two words'":     "without a shell",
		"/bin/a\n/bin/b":         "without a shell",
		"/usr/bin/true --all":    "",
		"/a/mos-snapraid s sync": "",
	} {
		s := DefaultSettings()
		s.After.Enabled, s.After.Command = true, command
		err := s.Check()
		if say == "" && err != nil || say != "" && (err == nil || !strings.Contains(err.Error(), say)) {
			t.Errorf("%q: %v", command, err)
		}
		s.After.Enabled = false
		if err := s.Check(); err != nil {
			t.Errorf("%q off: %v", command, err)
		}
	}
	s := DefaultSettings()
	s.After = AfterRun{Enabled: true, Command: "/bin/true", Minutes: 0}
	if s.Check() == nil {
		t.Error("no time limit accepted")
	}
}
