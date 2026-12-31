package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"mover/internal/mover"
)

type fake struct{ mounts map[string]string }

func (f fake) Mounted(p string) (bool, error)             { _, ok := f.mounts[p]; return ok, nil }
func (f fake) Mounts() (map[string]string, error)         { return f.mounts, nil }
func (f fake) Usage(string) (uint64, uint64, bool, error) { return 1 << 41, 1 << 40, false, nil }

// setup points the program at a made-up system and returns its root.
func setup(t *testing.T) string {
	root := t.TempDir()
	p := func(rel string) string { return filepath.Join(root, rel) }
	for _, d := range []string{"plugin", "mnt/fast/media", "mnt/slow", "config"} {
		if err := os.MkdirAll(p(d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write(t, p("pools.json"), `[{"name":"fast","type":"xfs"},{"name":"slow","type":"btrfs"}]`)
	write(t, p("mnt/fast/media/f"), "data")
	write(t, p("notify"), "#!/bin/sh\necho \"$*\" >>"+p("notes")+"\n")
	write(t, p("cron_update"), "#!/bin/sh\necho x >>"+p("updates")+"\n")
	write(t, p("notes"), "")
	for _, s := range []string{"notify", "cron_update"} {
		if err := os.Chmod(p(s), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	dir, runtimeDir, logFile = p("plugin"), p("run"), p("log")
	cronFile, cronUpdate, notifier = p("config/cron.json"), p("cron_update"), p("notify")
	base = mover.Options{Host: fake{map[string]string{p("mnt/fast"): "xfs", p("mnt/slow"): "btrfs"}},
		PoolsFile: p("pools.json"), Mnt: p("mnt"), Branches: p("mergerfs")}
	return root
}

func write(t *testing.T, file, content string) {
	t.Helper()
	if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, file string) string {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func do(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := command(context.Background(), &out, args)
	return out.String(), err
}

const oneMove = `{"moves":[{"from":"fast","to":"slow","folder":"media"}],"keep_free_gib":0}`

func stays(t *testing.T, root string) {
	t.Helper()
	if read(t, root+"/mnt/fast/media/f") != "data" {
		t.Fatal("source changed")
	}
	if _, err := os.Stat(root + "/mnt/slow/media/f"); err == nil {
		t.Fatal("moved")
	}
}

func TestOffUntilConfigured(t *testing.T) {
	root := setup(t)
	for _, settings := range []string{"", read(t, "settings.json")} {
		if settings != "" {
			write(t, settingsFile(), settings)
		}
		for _, verb := range []string{"run", "start"} {
			out, err := do(t, verb)
			if err != nil || !strings.Contains(out, "no move is set up") {
				t.Errorf("%s: %q %v", verb, out, err)
			}
		}
		if _, err := do(t, "schedule"); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(cronFile); err == nil {
			t.Error("a cron job without the user's wish")
		}
		stays(t, root)
	}
}

// The page gets stderr of a command that fails, so the reason has to be there.
func TestRefusalIsJSONOnStderr(t *testing.T) {
	setup(t)
	write(t, settingsFile(), oneMove)
	var stdout, stderr bytes.Buffer
	if status := answer(context.Background(), &stdout, &stderr, []string{"start"}); status != 1 {
		t.Fatal("exit status", status)
	}
	var got map[string]string
	if err := json.Unmarshal(stderr.Bytes(), &got); err != nil || got["error"] != errNotPlanned.Error() || stdout.Len() != 0 {
		t.Fatalf("stdout %q, stderr %q, %v", stdout.String(), stderr.String(), err)
	}
}

func TestFailedFileExitsOne(t *testing.T) {
	root := setup(t)
	write(t, settingsFile(), oneMove)
	write(t, root+"/mnt/fast/media/big", strings.Repeat("x", 1<<20))
	if _, err := do(t, "plan"); err != nil {
		t.Fatal(err)
	}
	// No file may grow past this, so the copy of the big one fails.
	var was syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &was); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &syscall.Rlimit{Cur: 1 << 18, Max: was.Max}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Setrlimit(syscall.RLIMIT_FSIZE, &was) })
	var stdout, stderr bytes.Buffer
	status := answer(context.Background(), &stdout, &stderr, []string{"run", "--notify"})
	var s mover.Summary
	if err := json.Unmarshal(stdout.Bytes(), &s); err != nil || len(s.Failed) != 1 {
		t.Fatalf("no failed file: %s %s %v", stdout.String(), stderr.String(), err)
	}
	if status != 1 || !strings.Contains(stderr.String(), "failed to move") {
		t.Error("exit status", status, stderr.String())
	}
	if n := read(t, root+"/notes"); strings.Count(n, "-p warning") != 1 {
		t.Error("want one warning:", n)
	}
}

func TestConflictExitsZero(t *testing.T) {
	root := setup(t)
	write(t, settingsFile(), oneMove)
	if err := os.MkdirAll(root+"/mnt/slow/media", 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, root+"/mnt/slow/media/f", "other")
	if _, err := do(t, "plan"); err != nil {
		t.Fatal(err)
	}
	if out, err := do(t, "run"); err != nil || !strings.Contains(out, `"conflicts"`) {
		t.Error(out, err)
	}
}

// scheduled runs the command of the cron entry, as cron does, with program in
// the place of mos-mover.
func scheduled(t *testing.T, program string) {
	t.Helper()
	write(t, settingsFile(), strings.Replace(oneMove, `"keep_free_gib":0`, `"keep_free_gib":0,"schedule":{"enabled":true,"cron":"40 3 * * *"}`, 1))
	if _, err := do(t, "schedule"); err != nil {
		t.Fatal(err)
	}
	var list []map[string]any
	if err := json.Unmarshal([]byte(read(t, cronFile)), &list); err != nil || len(list) != 1 {
		t.Fatal(list, err)
	}
	line := strings.Replace(list[0]["command"].(string), "/usr/bin/plugins/mos-mover run --notify", program, 1)
	if out, err := exec.Command("sh", "-c", line).CombinedOutput(); err != nil {
		t.Fatal(string(out), err)
	}
}

func TestScheduledRunKeepsTheLogOfAnother(t *testing.T) {
	setup(t)
	write(t, logFile, "the run that is going on\n")
	scheduled(t, "echo another")
	if got := read(t, logFile); got != "the run that is going on\nanother\n" {
		t.Errorf("log: %q", got)
	}
}

func TestRunEmptiesTheLogOnlyWithTheLock(t *testing.T) {
	setup(t)
	write(t, settingsFile(), oneMove)
	if _, err := do(t, "plan"); err != nil {
		t.Fatal(err)
	}
	run := func() error {
		log, err := os.OpenFile(logFile, os.O_WRONLY|os.O_APPEND, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer log.Close()
		return command(context.Background(), log, []string{"run"})
	}
	write(t, logFile, "old lines\n")
	release, err := mover.Runtime(runtimeDir).Lock()
	if err != nil {
		t.Fatal(err)
	}
	if err := run(); err == nil || read(t, logFile) != "old lines\n" {
		t.Error("the log of a running run changed:", err, read(t, logFile))
	}
	release()
	if err := run(); err != nil {
		t.Fatal(err)
	}
	if got := read(t, logFile); strings.Contains(got, "old lines") || !strings.Contains(got, `"moved":1`) {
		t.Errorf("log: %q", got)
	}
}

func TestPlanBeforeRun(t *testing.T) {
	root := setup(t)
	write(t, settingsFile(), oneMove)
	for _, args := range [][]string{{"run", "--notify"}, {"start"}} {
		if _, err := do(t, args...); !errors.Is(err, errNotPlanned) {
			t.Errorf("%v: %v", args, err)
		}
	}
	stays(t, root)
	if n := read(t, root+"/notes"); !strings.Contains(n, "-p warning") || !strings.Contains(n, "plan") {
		t.Error("the refusal of a scheduled run was not told:", n)
	}
	out, err := do(t, "plan", "--brief")
	if err != nil || !strings.Contains(out, `"files":1`) {
		t.Fatal(out, err)
	}
	stays(t, root)
	// Another folder than the one that was planned.
	write(t, settingsFile(), strings.Replace(oneMove, `"media"`, `"other"`, 1))
	if _, err := do(t, "run"); !errors.Is(err, errNotPlanned) {
		t.Error("changed moves ran unplanned:", err)
	}
	write(t, settingsFile(), oneMove)
	out, err = do(t, "run", "--notify")
	var s mover.Summary
	if err != nil || json.Unmarshal([]byte(out), &s) != nil || s.Moved != 1 {
		t.Fatal(out, err)
	}
	if read(t, root+"/mnt/slow/media/f") != "data" {
		t.Error("not moved")
	}
}

func TestNotifications(t *testing.T) {
	root := setup(t)
	write(t, settingsFile(), strings.Replace(oneMove, `"keep_free_gib":0`, `"keep_free_gib":0,"notify_moved":true`, 1))
	write(t, root+"/mnt/fast/media/both", "a")
	if err := os.MkdirAll(root+"/mnt/slow/media", 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, root+"/mnt/slow/media/both", "b")
	if _, err := do(t, "plan"); err != nil {
		t.Fatal(err)
	}
	if _, err := do(t, "run", "--notify"); err != nil {
		t.Fatal(err)
	}
	if n := read(t, root+"/notes"); !strings.Contains(n, "1 present on both pools") {
		t.Error(n)
	}
	// Control: without a problem the number moved is told.
	write(t, root+"/notes", "")
	if err := os.Remove(root + "/mnt/fast/media/both"); err != nil {
		t.Fatal(err)
	}
	write(t, root+"/mnt/fast/media/g", "g")
	if _, err := do(t, "run", "--notify"); err != nil {
		t.Fatal(err)
	}
	if n := read(t, root+"/notes"); !strings.Contains(n, "1 files moved") {
		t.Error(n)
	}
}

func TestSchedule(t *testing.T) {
	root := setup(t)
	other := `[{"id":"1","name":"mine","schedule":"@daily","command":"true","enabled":true,"extra":7}]`
	write(t, cronFile, other)
	on := `{"schedule":{"enabled":true,"cron":"5 */2 * * 1-5"}}`
	write(t, settingsFile(), on)
	for range 2 { // as at every boot
		if _, err := do(t, "schedule"); err != nil {
			t.Fatal(err)
		}
	}
	var list []map[string]any
	if err := json.Unmarshal([]byte(read(t, cronFile)), &list); err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0]["extra"] != 7.0 || list[1]["id"] != jobID || list[1]["schedule"] != "5 */2 * * 1-5" ||
		!strings.HasPrefix(list[1]["command"].(string), "/usr/bin/plugins/mos-mover run --notify") {
		t.Fatalf("%v", list)
	}
	if read(t, root+"/updates") == "" {
		t.Error("cron was not told")
	}
	// A bad schedule takes our job out and says so; the others stay.
	write(t, settingsFile(), `{"schedule":{"enabled":true,"cron":"99 * * * *"}}`)
	if _, err := do(t, "schedule"); err == nil {
		t.Error("99 accepted")
	}
	if c := read(t, cronFile); strings.Contains(c, jobID) || !strings.Contains(c, "mine") {
		t.Error(c)
	}
	write(t, settingsFile(), on)
	if _, err := do(t, "schedule"); err != nil {
		t.Fatal(err)
	}
	if _, err := do(t, "remove"); err != nil {
		t.Fatal(err)
	}
	if c := read(t, cronFile); strings.Contains(c, jobID) || !strings.Contains(c, "mine") {
		t.Error("uninstall:", c)
	}
	write(t, cronFile, "{broken")
	if _, err := do(t, "schedule"); err == nil || read(t, cronFile) != "{broken" {
		t.Error("an unreadable cron list was touched:", err)
	}
}

// What is accepted here must be accepted by the real cron.
func TestCronExpressions(t *testing.T) {
	good := []string{"* * * * *", "*/5 * * * *", "0-59/2 0-23 1-31 1-12 0-7", "1,2,3 4 * * *", "09 08 * * *", "40 3 * * *"}
	bad := []string{"", "@daily", "* * * *", "60 * * * *", "* 24 * * *", "* * 0 * *", "* * * 13 *", "* * * * 8", "5-1 * * * *",
		"*/0 * * * *", "5/2 * * * *", "1,,2 * * * *", "+1 * * * *", "* * * * mon", "* * * * * reboot", "* * * * *\n* * * * *", "*/+2 * * * *", "*/2147483648 * * * *"}
	cron, lookErr := exec.LookPath("crontab")
	// crontab replaces the table of whoever runs this: only in test.sh's container.
	if os.Getenv("MOS_MOVER_OWN_CRONTAB") == "" {
		lookErr = errors.New("not asked to")
	}
	for _, at := range good {
		if err := checkCron(at); err != nil {
			t.Error(err)
		}
		if lookErr == nil {
			c := exec.Command(cron, "-")
			c.Stdin = strings.NewReader(at + " true\n")
			if out, err := c.CombinedOutput(); err != nil {
				t.Errorf("cron refuses %q: %s", at, out)
			}
		}
	}
	if lookErr != nil {
		t.Log("no crontab here: not compared with the real cron")
	}
	for _, at := range bad {
		if checkCron(at) == nil {
			t.Errorf("%q accepted", at)
		}
	}
}

func TestPoolsAndStatus(t *testing.T) {
	setup(t)
	out, err := do(t, "pools")
	if err != nil || !strings.Contains(out, `{"name":"fast","type":"xfs","mounted":true}`) {
		t.Error(out, err)
	}
	if out, err = do(t, "status"); err != nil || !strings.Contains(out, `"running":false`) {
		t.Error(out, err)
	}
	if out, err = do(t, "stop"); err != nil || !strings.Contains(out, `"stopping":false`) {
		t.Error(out, err)
	}
	for _, args := range [][]string{{}, {"nope"}, {"plan", "--x"}, {"status", "x"}} {
		if _, err := do(t, args...); err == nil {
			t.Errorf("%v accepted", args)
		}
	}
}

func TestScheduleRemovalIsTriedAgain(t *testing.T) {
	setup(t)
	write(t, cronUpdate, "#!/bin/sh\nexit 1\n")
	if err := os.Chmod(cronUpdate, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeCron(true, "40 3 * * *"); err == nil {
		t.Fatal("a failed update passed")
	}
	if err := writeCron(false, ""); err == nil {
		t.Error("the removal passed while MOS has not taken it up")
	}
	if err := writeCron(false, ""); err == nil {
		t.Error("the second try did nothing")
	}
}

// The command runs as root: only a settings file that root alone can write may
// name it, and its failure is the run's failure.
func TestCommandAfterRunIsGuarded(t *testing.T) {
	for _, c := range []struct {
		mode os.FileMode
		end  string
		ran  bool
		want string
	}{
		{0o644, "exit 0", true, ""},
		{0o664, "exit 0", os.Getegid() == 0, ""},
		{0o666, "exit 0", false, "others than root"},
		{0o644, "exit 4", true, "end code 4"},
	} {
		root := setup(t)
		write(t, root+"/hook", "#!/bin/sh\ntouch "+root+"/ran\n"+c.end+"\n")
		if err := os.Chmod(root+"/hook", 0o755); err != nil {
			t.Fatal(err)
		}
		write(t, settingsFile(), `{"moves":[{"from":"fast","to":"slow","folder":"media"}],"keep_free_gib":0,
		 "after_run":{"enabled":true,"command":"`+root+`/hook"}}`)
		if err := os.Chmod(settingsFile(), c.mode); err != nil {
			t.Fatal(err)
		}
		if _, err := do(t, "plan"); err != nil {
			t.Fatal(err)
		}
		_, err := do(t, "run", "--notify")
		if _, e := os.Stat(root + "/ran"); (e == nil) != c.ran {
			t.Errorf("%v: ran %v, want %v", c.mode, e == nil, c.ran)
		}
		want := c.want
		if !c.ran && want == "" {
			want = "others than root"
		}
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%v: %v, want %q", c.mode, err, want)
		}
		if want != "" && !strings.Contains(read(t, root+"/notes"), "command after the run") {
			t.Errorf("no notification: %q", read(t, root+"/notes"))
		}
	}
}
