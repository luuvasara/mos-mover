// mos-mover moves folders from one MOS pool to another, as set up on the
// plugin's page. usage: mos-mover plan|run|start|stop|status|pools|schedule|remove
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"mover/internal/mover"
)

// The places the program uses; tests point them elsewhere.
var (
	dir        = "/boot/optional/plugins/mover"
	runtimeDir = "/run/mos-mover"
	logFile    = "/var/log/mos-mover.log"
	cronFile   = "/boot/config/system/cron.json"
	cronUpdate = "/usr/local/bin/mos-cron_update"
	notifier   = "/usr/local/bin/notify"
	base       mover.Options // empty: the real system
)

const jobID = "mos-mover"

func settingsFile() string { return filepath.Join(dir, "settings.json") }

// plannedFile remembers which moves were last shown as a plan.
func plannedFile() string { return filepath.Join(dir, "planned") }

func options() (mover.Options, error) {
	o := base
	var err error
	o.Settings, err = mover.ReadSettings(settingsFile())
	return o, err
}

var errNotPlanned = errors.New("these moves have not been shown as a plan yet, so nothing moved. Press \"Save and show the plan\" on the Mover page (or run mos-mover plan), look at what would move, then start again")

func planned(s mover.Settings) error {
	b, err := os.ReadFile(plannedFile())
	if errors.Is(err, fs.ErrNotExist) || err == nil && strings.TrimSpace(string(b)) != s.Hash() {
		return errNotPlanned
	}
	return err
}

// shorten keeps a plan small enough for the page; the counts stay whole.
func shorten(p *mover.Plan) {
	const most = 100
	p.Items = p.Items[:min(len(p.Items), most)]
	p.Skipped = p.Skipped[:min(len(p.Skipped), most)]
	p.Conflicts = p.Conflicts[:min(len(p.Conflicts), most)]
	p.NoSpace = p.NoSpace[:min(len(p.NoSpace), most)]
}

func plan(out io.Writer, brief bool) error {
	o, err := options()
	if err != nil {
		return err
	}
	p, err := mover.MovePlan(o)
	if err != nil {
		return err
	}
	if brief {
		shorten(p)
	}
	// Noted only once it has been shown.
	if err := show(out, p); err != nil {
		return err
	}
	if len(o.Settings.Moves) > 0 {
		if err := os.WriteFile(plannedFile(), []byte(o.Settings.Hash()+"\n"), 0o644); err != nil {
			return fmt.Errorf("the plan could not be noted, so a run would refuse: %w", err)
		}
	}
	return nil
}

func show(out io.Writer, v any) error {
	return json.NewEncoder(out).Encode(v)
}

// ready says why a run would not start, without starting one. skip is a reason
// that is no fault.
func ready() (o mover.Options, skip string, err error) {
	if o, err = options(); err != nil {
		return o, "", err
	}
	if len(o.Settings.Moves) == 0 {
		return o, "no move is set up; add one on the Mover page, ex. folder media from pool fast to pool slow", nil
	}
	if err = planned(o.Settings); err != nil {
		return o, "", err
	}
	if o.Settings.SkipParity {
		busy, err := mover.ParityBusy(o)
		if err != nil {
			return o, "", err
		}
		if busy {
			return o, "a parity check or rebuild of a NonRAID pool is running and both would be much slower; files move at a later run, or switch \"Skip runs during a parity check\" off", nil
		}
	}
	return o, "", nil
}

func tell(priority, message string) {
	// The result is also printed; a lost notification changes nothing.
	if err := exec.Command(notifier, "-t", "Mover", "-m", message, "-p", priority).Run(); err != nil {
		fmt.Fprintln(os.Stderr, "notification not sent:", err)
	}
}

func run(ctx context.Context, out io.Writer, notify bool) (err error) {
	say := func(priority, message string) {
		if notify {
			tell(priority, message)
		}
	}
	defer func() {
		// Failed files are told below, with the counts.
		if err != nil && !errors.Is(err, errFailed) && !errors.Is(err, errCommand) {
			say("warning", err.Error())
		}
	}()
	o, skip, err := ready()
	if err != nil {
		return err
	}
	if skip != "" {
		if len(o.Settings.Moves) > 0 {
			say("normal", "Nothing moved: "+skip)
		}
		return show(out, map[string]string{"skipped": skip})
	}
	o.Locked = func() { emptyLog(out) }
	if o.Settings.After.Enabled {
		o.NoCommand = trusted(settingsFile())
	}
	s, err := mover.Run(ctx, o, mover.Runtime(runtimeDir))
	if err != nil {
		return err
	}
	if err := show(out, s); err != nil {
		return err
	}
	problems := len(s.Failed) + len(s.NoSpace) + len(s.Conflicts)
	switch {
	case s.Stopped && len(s.Failed) == 0:
		say("normal", fmt.Sprintf("The run was %s. %d files moved; the others are still in their old place and move at the next run", s.StopReason, s.Moved))
	case problems > 0:
		say("warning", fmt.Sprintf("%d moved; %d failed, %d without room, %d present on both pools. Nothing was lost or overwritten; the list is in %s", s.Moved, len(s.Failed), len(s.NoSpace), len(s.Conflicts), logFile))
	case o.Settings.Notify && s.Moved > 0:
		say("normal", fmt.Sprintf("%d files moved", s.Moved))
	}
	var after error
	if a := s.After; a != nil && a.Error != "" {
		after = fmt.Errorf("%w: %s (end code %d): %s", errCommand, a.Command, a.Code, a.Error)
		say("warning", after.Error())
	}
	// Conflicts, open files and full targets are results; a failure is not.
	if n := len(s.Failed); n > 0 {
		return fmt.Errorf("%w: %d, listed with their reasons under \"failed\"", errFailed, n)
	}
	return after
}

var (
	errFailed  = errors.New("files failed to move")
	errCommand = errors.New("the command after the run did not succeed")
)

// trusted says why the command in the settings file must not be run. It runs as
// root, so only root may have been able to write it. MOS lets only its
// administrators save a plugin's settings; this guards the file itself.
func trusted(file string) error {
	fi, err := os.Stat(file)
	if err != nil {
		return err
	}
	st := fi.Sys().(*syscall.Stat_t)
	mode := fi.Mode().Perm()
	// Root's group may write: MOS keeps the mode of the file as it came.
	if int(st.Uid) != os.Geteuid() || mode&0o002 != 0 || mode&0o020 != 0 && st.Gid != 0 {
		return fmt.Errorf("%s belongs to user %d, group %d with mode %04o, so others than root may have written it and the command in it was not run; give it to root alone, ex. chown root:root and chmod 644", file, st.Uid, st.Gid, mode)
	}
	return nil
}

// emptyLog starts the log anew for the run that holds the lock. Whoever writes
// there appends, so a run that only finds another one empties nothing.
func emptyLog(out io.Writer) {
	f, ok := out.(*os.File)
	if !ok {
		return
	}
	a, errA := f.Stat()
	b, errB := os.Stat(logFile)
	// Only the log: a terminal or a file of the caller's is left as it is.
	if errA == nil && errB == nil && os.SameFile(a, b) {
		if err := f.Truncate(0); err != nil {
			fmt.Fprintln(os.Stderr, "the log was not emptied:", err)
		}
	}
}

// start begins a run that goes on after the caller has its answer: MOS ends
// what a page asks for after a time.
func start(out io.Writer) error {
	_, skip, err := ready()
	if err != nil {
		return err
	}
	if skip != "" {
		return show(out, map[string]string{"skipped": skip})
	}
	release, err := mover.Runtime(runtimeDir).Lock()
	if err != nil {
		return err
	}
	release()
	log, err := os.OpenFile(logFile, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer log.Close()
	self, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(self, "run", "--notify")
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return show(out, map[string]bool{"started": true})
}

// cronRange holds the limits of minute, hour, day, month and weekday.
var cronRange = [5][2]int{{0, 59}, {0, 23}, {1, 31}, {1, 12}, {0, 7}}

// checkCron accepts five numeric fields that cron itself takes. One bad line
// makes cron refuse the whole table, with every other job of the server.
func checkCron(at string) error {
	bad := fmt.Errorf("schedule %q is not usable: give five fields (minute hour day month weekday) of numbers, *, ranges, lists and steps, ex. 40 3 * * * for every night at 03:40", at)
	fields := strings.Split(at, " ")
	if len(fields) != 5 {
		return bad
	}
	for i, field := range fields {
		for _, part := range strings.Split(field, ",") {
			span, step, stepped := strings.Cut(part, "/")
			if n, err := strconv.Atoi(step); stepped && (err != nil || n < 1 || n > math.MaxInt32 || step[0] == '+' || span != "*" && !strings.Contains(span, "-")) {
				return bad
			}
			if span == "*" {
				continue
			}
			low, high, ranged := strings.Cut(span, "-")
			if !ranged {
				high = low
			}
			a, errA := strconv.ParseUint(low, 10, 8)
			b, errB := strconv.ParseUint(high, 10, 8)
			if errA != nil || errB != nil || int(a) < cronRange[i][0] || int(b) > cronRange[i][1] || a > b {
				return bad
			}
		}
	}
	return nil
}

// writeCron puts the plugin's own entry into MOS's cron list, or removes it.
// Other entries are kept as they are.
func writeCron(on bool, at string) error {
	if err := os.MkdirAll(filepath.Dir(cronFile), 0o755); err != nil {
		return err
	}
	// One change of the list at a time: the page and a terminal may both ask.
	dir, err := os.Open(filepath.Dir(cronFile))
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := syscall.Flock(int(dir.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	// The mark stays while the list is saved but MOS has not taken it up.
	pending := cronFile + ".mos-mover-pending"
	update := func() error {
		if out, err := exec.Command(cronUpdate).CombinedOutput(); err != nil {
			return fmt.Errorf("%s failed, so the schedule may not be active: %w %s", cronUpdate, err, out)
		}
		return os.Remove(pending)
	}
	var list []map[string]any
	b, err := os.ReadFile(cronFile)
	if err == nil && len(strings.TrimSpace(string(b))) > 0 {
		err = json.Unmarshal(b, &list)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("the schedule was not changed, as MOS's cron list %s cannot be read: %w. Repair that file, then save again", cronFile, err)
	}
	had := len(list)
	list = slices.DeleteFunc(list, func(e map[string]any) bool { return e["id"] == jobID })
	if !on && len(list) == had {
		if _, err := os.Stat(pending); err != nil {
			return nil
		}
		return update()
	}
	if on {
		list = append(list, map[string]any{"id": jobID, "name": "Mover", "schedule": at, "enabled": true, "scriptPath": nil,
			"command": "/usr/bin/plugins/mos-mover run --notify >> " + logFile + " 2>&1"})
	}
	if list == nil {
		list = []map[string]any{}
	}
	b, err = json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(cronFile), "cron-*.mos-mover")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(append(b, '\n'))
	err = errors.Join(err, f.Chmod(0o644))
	if err := errors.Join(err, f.Sync(), f.Close()); err != nil {
		return errors.Join(err, os.Remove(tmp))
	}
	if err := os.WriteFile(pending, nil, 0o644); err != nil {
		return errors.Join(err, os.Remove(tmp))
	}
	if err := os.Rename(tmp, cronFile); err != nil {
		return errors.Join(err, os.Remove(tmp))
	}
	return update()
}

// schedule applies the saved schedule. It is off until the user switches it on.
func schedule(out io.Writer) error {
	o, err := options()
	if err == nil && o.Settings.Schedule.Enabled {
		err = checkCron(o.Settings.Schedule.Cron)
	}
	if err != nil {
		return errors.Join(err, writeCron(false, ""))
	}
	if err := writeCron(o.Settings.Schedule.Enabled, o.Settings.Schedule.Cron); err != nil {
		return err
	}
	return show(out, map[string]bool{"scheduled": o.Settings.Schedule.Enabled})
}

func pools(out io.Writer) error {
	o := base
	if o.Host == nil {
		o.Host = mover.Linux{}
	}
	if o.PoolsFile == "" {
		o.PoolsFile, o.Mnt, o.Branches = "/boot/config/pools.json", "/mnt", "/var/mergerfs"
	}
	list, err := o.Pools()
	if err != nil {
		return err
	}
	type entry struct {
		Name    string `json:"name"`
		Type    string `json:"type"`
		Mounted bool   `json:"mounted"`
	}
	all := []entry{}
	for _, p := range list {
		all = append(all, entry{p.Name, p.Type, o.Mounted(p)})
	}
	return show(out, map[string]any{"pools": all})
}

const usage = "usage: mos-mover plan [--brief] | run [--notify] | start | stop | status | pools | schedule | remove. " +
	"run exits 1 when a file failed to move or the run could not go on; conflicts, open files and full targets exit 0"

func command(ctx context.Context, out io.Writer, args []string) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	flag := ""
	if len(args) == 2 {
		flag = args[1]
	}
	switch {
	case args[0] == "plan" && len(args) <= 2 && (flag == "" || flag == "--brief"):
		return plan(out, flag != "")
	case args[0] == "run" && len(args) <= 2 && (flag == "" || flag == "--notify"):
		return run(ctx, out, flag != "")
	case len(args) != 1:
	case args[0] == "start":
		return start(out)
	case args[0] == "stop":
		running, err := mover.Runtime(runtimeDir).Stop()
		if err != nil {
			return err
		}
		return show(out, map[string]bool{"stopping": running})
	case args[0] == "status":
		s, err := mover.Runtime(runtimeDir).Status()
		if err != nil {
			return err
		}
		// The page shows counts and a few names.
		for _, list := range []*[]mover.Note{&s.Summary.Skipped, &s.Summary.Conflicts, &s.Summary.NoSpace, &s.Summary.Failed} {
			(*list) = (*list)[:min(len(*list), 20)]
		}
		return show(out, s)
	case args[0] == "pools":
		return pools(out)
	case args[0] == "schedule":
		return schedule(out)
	case args[0] == "remove": // at uninstall
		_, stopErr := mover.Runtime(runtimeDir).Stop()
		return errors.Join(stopErr, writeCron(false, ""))
	}
	return errors.New(usage)
}

// answer runs one command and returns its exit status. A refusal is JSON on
// stderr: of a command that fails, MOS hands the page stderr and drops stdout.
func answer(ctx context.Context, stdout, stderr io.Writer, args []string) int {
	err := command(ctx, stdout, args)
	if err == nil {
		return 0
	}
	if show(stderr, map[string]string{"error": err.Error()}) != nil {
		fmt.Fprintln(stderr, err)
	}
	return 1
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	status := answer(ctx, os.Stdout, os.Stderr, os.Args[1:])
	stop()
	os.Exit(status)
}
