package mover

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The folder "media" on the source pool "fast" (one file system) and on the two
// disks of the mergerfs pool "slow".
const (
	fast  = "mnt/fast/media/"
	disk1 = "mergerfs/slow/disk1/media/"
	disk2 = "mergerfs/slow/disk2/media/"
)

// fake is a host where the folders of the pools count as mounted.
type fake struct {
	mounts map[string]string
	free   map[string]uint64
}

func (f fake) Mounted(p string) (bool, error)     { _, ok := f.mounts[p]; return ok, nil }
func (f fake) Mounts() (map[string]string, error) { return f.mounts, nil }
func (f fake) Usage(p string) (uint64, uint64, bool, error) {
	free, ok := f.free[p]
	if !ok {
		free = 1 << 40
	}
	return 1 << 41, free, false, nil
}

type lab struct {
	t    *testing.T
	root string
	rt   Runtime
	o    Options
	host fake
}

const poolList = `[{"name":"fast","type":"xfs","data_devices":[{"slot":1}]},
 {"name":"slow","type":"mergerfs","data_devices":[{"slot":1},{"slot":"2"}],"parity_devices":[]}]`

func newLab(t *testing.T) *lab {
	return labIn(t, t.TempDir())
}

func labIn(t *testing.T, root string) *lab {
	l := &lab{t: t, root: root, rt: Runtime(filepath.Join(root, "run"))}
	l.host = fake{mounts: map[string]string{}, free: map[string]uint64{}}
	for dir, kind := range map[string]string{"mnt/fast": "xfs", "mnt/slow": "fuse.mergerfs", "mergerfs/slow/disk1": "xfs", "mergerfs/slow/disk2": "xfs"} {
		l.mkdir(dir)
		l.host.mounts[l.p(dir)] = kind
	}
	l.write("pools.json", poolList)
	s := DefaultSettings()
	s.KeepFree = 0
	s.Moves = []Move{{From: "fast", To: "slow", Folder: "media"}}
	l.o = Options{Settings: s, Host: l.host, Proc: "/proc", Sys: "/sys",
		PoolsFile: l.p("pools.json"), Mnt: l.p("mnt"), Branches: l.p("mergerfs")}
	return l
}

func (l *lab) p(rel string) string { return filepath.Join(l.root, rel) }

func (l *lab) must(err error) {
	l.t.Helper()
	if err != nil {
		l.t.Fatal(err)
	}
}

func (l *lab) mkdir(rel string) { l.must(os.MkdirAll(l.p(rel), 0o775)) }

func (l *lab) write(rel, content string) {
	l.t.Helper()
	l.mkdir(filepath.Dir(rel))
	l.must(os.WriteFile(l.p(rel), []byte(content), 0o664))
}

func (l *lab) has(rel, content string) {
	l.t.Helper()
	b, err := os.ReadFile(l.p(rel))
	if err != nil || string(b) != content {
		l.t.Errorf("%s: %d bytes %.40q, %v; want %d bytes %.40q", rel, len(b), b, err, len(content), content)
	}
}

func (l *lab) gone(rel string) {
	l.t.Helper()
	if _, err := os.Lstat(l.p(rel)); !errors.Is(err, fs.ErrNotExist) {
		l.t.Errorf("%s is still there (%v)", rel, err)
	}
}

func (l *lab) move(step func(string) error) *Summary {
	l.t.Helper()
	s, err := move(context.Background(), l.o, l.rt, step)
	l.must(err)
	return s
}

// noLeftovers fails on any temporary file or journal.
func (l *lab) noLeftovers() {
	l.t.Helper()
	l.must(filepath.WalkDir(l.root, func(p string, d fs.DirEntry, err error) error {
		if err == nil && (strings.HasPrefix(d.Name(), tmpPrefix) || strings.HasPrefix(d.Name(), "journal")) {
			l.t.Errorf("left over: %s", p)
		}
		return err
	}))
}

// tree describes everything below the lab but the runtime folder.
func (l *lab) tree() string {
	var b strings.Builder
	l.must(filepath.WalkDir(l.root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == string(l.rt) {
			return filepath.SkipDir
		}
		st := stat(l.t, p)
		fmt.Fprintln(&b, p, st.Mode, st.Size, st.Mtim, st.Ctim)
		return nil
	}))
	return b.String()
}

func stat(t *testing.T, p string) *syscall.Stat_t {
	t.Helper()
	fi, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Sys().(*syscall.Stat_t)
}

func TestMoveKeepsEverything(t *testing.T) {
	l := newLab(t)
	// One disk has much more room, so that everything goes there.
	l.host.free[l.p("mergerfs/slow/disk2")] = 1 << 30
	l.write(fast+"a/b/file", "content")
	l.mkdir(fast + "empty")
	f := l.p(fast + "a/b/file")
	l.must(os.Link(f, l.p(fast+"a/second-name")))
	l.must(os.Symlink("b/file", l.p(fast+"a/link")))
	sparse, err := os.Create(l.p(fast + "sparse"))
	l.must(err)
	_, err = sparse.WriteAt([]byte("end"), 32<<20)
	l.must(err)
	l.must(sparse.Close())
	when := time.Date(2020, 3, 4, 5, 6, 7, 8, time.UTC)
	root := os.Getuid() == 0
	if root {
		for _, p := range []string{f, l.p(fast + "a"), l.p(fast + "a/link")} {
			l.must(os.Lchown(p, 500, 500))
		}
	}
	l.must(os.Chmod(f, 0o640|os.ModeSetgid))
	xattr := syscall.Setxattr(f, "user.note", []byte("kept"), 0) == nil &&
		syscall.Setxattr(l.p(fast+"a"), "user.dir", []byte("too"), 0) == nil
	l.must(os.Chtimes(f, when, when))
	l.must(os.Chtimes(l.p(fast+"a"), when, when))
	wantMode := stat(t, f).Mode

	s := l.move(nil)
	if len(s.Failed)+len(s.Skipped)+len(s.Conflicts)+len(s.NoSpace) != 0 || s.Moved != 4 {
		t.Fatalf("%+v", s)
	}
	l.has(disk1+"a/b/file", "content")
	l.has(disk1+"a/second-name", "content")
	l.gone(fast + "a")
	l.gone(fast + "sparse")
	l.gone(fast + "empty")
	if _, err := os.Stat(l.p(fast)); err != nil {
		t.Error("the folder of the move must stay:", err)
	}
	if _, err := os.Stat(l.p(disk1 + "empty")); err != nil {
		t.Error("empty folder did not arrive:", err)
	}
	st := stat(t, l.p(disk1+"a/b/file"))
	if st.Mode != wantMode || st.Mtim.Sec != when.Unix() || st.Mtim.Nsec != 8 {
		t.Errorf("mode %o want %o, mtime %v", st.Mode, wantMode, st.Mtim)
	}
	if root && (st.Uid != 500 || st.Gid != 500 || stat(t, l.p(disk1+"a")).Uid != 500 || stat(t, l.p(disk1+"a/link")).Uid != 500) {
		t.Error("owner lost")
	} else if !root {
		t.Log("not root: owners not tested")
	}
	if stat(t, l.p(disk1+"a/second-name")).Ino != st.Ino {
		t.Error("hard link became two files")
	}
	if got := stat(t, l.p(disk1+"a")).Mtim.Sec; got != when.Unix() {
		t.Errorf("folder time %d", got)
	}
	if target, err := os.Readlink(l.p(disk1 + "a/link")); err != nil || target != "b/file" {
		t.Errorf("link: %q %v", target, err)
	}
	if st := stat(t, l.p(disk1+"sparse")); st.Size != 32<<20+3 || st.Blocks*512 > 1<<20 {
		t.Errorf("sparse file: size %d, %d bytes on disk", st.Size, st.Blocks*512)
	}
	if xattr {
		for path, want := range map[string]string{disk1 + "a/b/file": "kept", disk1 + "a": "too"} {
			name := map[string]string{"kept": "user.note", "too": "user.dir"}[want]
			buf := make([]byte, 16)
			n, err := syscall.Getxattr(l.p(path), name, buf)
			if err != nil || string(buf[:n]) != want {
				t.Error("attribute lost:", path, err)
			}
		}
	} else {
		t.Log("no user attributes on this file system: not tested")
	}
	l.noLeftovers()
}

func TestPlanChangesNothing(t *testing.T) {
	l := newLab(t)
	l.write(fast+"a/f", "1")
	l.mkdir(fast + "empty")
	before := l.tree()
	p, err := MovePlan(l.o)
	l.must(err)
	if p.Files != 2 || len(p.Items) != 2 {
		t.Fatalf("%+v", p)
	}
	if after := l.tree(); after != before {
		t.Errorf("a plan wrote:\n%s\n%s", before, after)
	}
}

func TestNoMovesMoveNothing(t *testing.T) {
	l := newLab(t)
	l.write(fast+"f", "1")
	l.o.Settings.Moves = nil
	if s := l.move(nil); s.Moved != 0 || s.Planned != 0 {
		t.Fatalf("%+v", s)
	}
	l.has(fast+"f", "1")
}

func TestConflictNeverOverwrites(t *testing.T) {
	l := newLab(t)
	l.write(fast+"differs", "new")
	l.write(disk2+"differs", "old")
	l.write(fast+"same", "x")
	l.write(disk1+"same", "x")
	l.write(fast+"kind", "file")
	l.mkdir(disk1 + "kind")
	s := l.move(nil)
	if len(s.Conflicts) != 3 || s.Moved != 0 {
		t.Fatalf("%+v", s)
	}
	l.has(fast+"differs", "new")
	l.has(disk2+"differs", "old")
	l.has(fast+"same", "x")
	l.gone(disk1 + "differs")
}

// A file that appears at the target after the plan is not overwritten either.
func TestTargetAppearsDuringCopy(t *testing.T) {
	l := newLab(t)
	l.write(fast+"f", "ours")
	s := l.move(func(step string) error {
		if step == "copied" {
			l.write(disk1+"f", "theirs")
		}
		return nil
	})
	if s.Moved != 0 || len(s.Conflicts) != 1 {
		t.Fatalf("%+v", s)
	}
	l.has(fast+"f", "ours")
	l.has(disk1+"f", "theirs")
	l.noLeftovers()
}

// The same name on two disks of the source pool: neither is moved.
func TestTwiceOnSource(t *testing.T) {
	l := newLab(t)
	l.o.Settings.Moves = []Move{{From: "slow", To: "fast", Folder: "media"}}
	l.write(disk1+"f", "one")
	l.write(disk2+"f", "two")
	l.write(disk2+"g", "g")
	s := l.move(nil)
	if s.Moved != 1 || len(s.Conflicts) != 2 {
		t.Fatalf("%+v", s)
	}
	l.has(disk1+"f", "one")
	l.has(disk2+"f", "two")
	l.has(fast+"g", "g")
	l.gone(fast + "f")
}

func TestOpenFilesStay(t *testing.T) {
	l := newLab(t)
	l.write(fast+"held", "x")
	l.write(fast+"other", "y")
	l.write(fast+"free", "z")
	// Open in this process: only the lease can see it.
	held, err := os.Open(l.p(fast + "held"))
	l.must(err)
	defer held.Close()
	// Open in another process: the scan of /proc sees it.
	f, err := os.Open(l.p(fast + "other"))
	l.must(err)
	cmd := exec.Command("sleep", "20")
	cmd.Stdin = f
	l.must(cmd.Start())
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	l.must(f.Close())
	if !openFiles("/proc", "/sys")[fileID{uint64(stat(t, l.p(fast+"other")).Dev), stat(t, l.p(fast+"other")).Ino}] {
		t.Error("the scan missed a file another process has open")
	}
	s := l.move(nil)
	if s.Moved != 1 || len(s.Skipped) != 2 {
		t.Fatalf("%+v", s)
	}
	l.has(fast+"held", "x")
	l.has(fast+"other", "y")
	l.has(disk1+"free", "z")
}

// A program that opens a file while it is being moved must lose nothing.
func TestWriterArrivesDuringMove(t *testing.T) {
	l := newLab(t)
	l.write(fast+"f", "start,")
	var writer *exec.Cmd
	s := l.move(func(step string) error {
		if step == "copied" {
			writer = exec.Command("sh", "-c", `printf more >>"$0"`, l.p(fast+"f"))
			l.must(writer.Start())
			time.Sleep(500 * time.Millisecond) // it now waits for the lease
		}
		return nil
	})
	l.must(writer.Wait())
	if s.Moved != 0 || len(s.Skipped) != 1 {
		t.Fatalf("%+v", s)
	}
	l.has(fast+"f", "start,more")
	l.gone(disk1 + "f")
	l.noLeftovers()
}

// Neither a new content time nor new rights may be lost with the source.
func TestChangedSourceStays(t *testing.T) {
	for name, change := range map[string]func(string) error{
		"time":  func(f string) error { return os.Chtimes(f, time.Now(), time.Unix(1, 0)) },
		"mode":  func(f string) error { return os.Chmod(f, 0o600) },
		"xattr": func(f string) error { return syscall.Setxattr(f, "user.late", []byte("1"), 0) },
	} {
		for _, at := range []string{"copied", "synced"} {
			t.Run(name+" "+at, func(t *testing.T) {
				l := newLab(t)
				l.write(fast+"f", "x")
				s := l.move(func(step string) error {
					if step == at { // no open, so only the comparison can notice
						time.Sleep(20 * time.Millisecond) // the change time has a coarse clock
						l.must(change(l.p(fast + "f")))
					}
					return nil
				})
				if s.Moved != 0 || len(s.Skipped) != 1 {
					t.Fatalf("%+v", s)
				}
				l.has(fast+"f", "x")
				l.gone(disk1 + "f")
				l.noLeftovers()
			})
		}
	}
}

var big = strings.Repeat("0123456789abcdef", 1<<16)

// complete fails unless both names of the file are whole on at least one side.
func complete(l *lab, content string) {
	l.t.Helper()
	for _, name := range []string{"d/f", "d/g"} {
		a, _ := os.ReadFile(l.p(fast + name))
		b, _ := os.ReadFile(l.p(disk1 + name))
		if string(a) != content && string(b) != content {
			l.t.Fatalf("%s is complete on neither side (%d and %d bytes)", name, len(a), len(b))
		}
		// A final name never holds half a file.
		if len(b) != 0 && string(b) != content {
			l.t.Fatalf("%s is half made on the target: %d bytes", name, len(b))
		}
	}
}

func finished(l *lab, content string) {
	l.t.Helper()
	s := l.move(nil)
	if len(s.Failed)+len(s.Conflicts) != 0 {
		l.t.Fatalf("%+v", s)
	}
	for _, name := range []string{"d/f", "d/g"} {
		l.has(disk1+name, content)
		l.gone(fast + name)
	}
	if stat(l.t, l.p(disk1+"d/f")).Ino != stat(l.t, l.p(disk1+"d/g")).Ino {
		l.t.Error("hard link became two files")
	}
	l.noLeftovers()
}

func pair(l *lab, content string) {
	l.write(fast+"d/f", content)
	l.must(os.Link(l.p(fast+"d/f"), l.p(fast+"d/g")))
}

// As at a power cut: nothing is cleaned up.
func TestKilledAtEveryStep(t *testing.T) {
	for _, at := range []string{"journal", "created", "chunk", "copied", "verify", "linked0", "linked1", "synced", "removed0", "removed1", "removed"} {
		t.Run(at, func(t *testing.T) {
			l := newLab(t)
			pair(l, big)
			hit := false
			l.move(func(step string) error {
				if step == at {
					hit = true
					return errKilled
				}
				return nil
			})
			if !hit {
				t.Fatal("step never reached")
			}
			if at == "removed" { // the names are gone from the source already
				l.has(disk1+"d/f", big)
				l.has(disk1+"d/g", big)
			}
			complete(l, big)
			finished(l, big)
		})
	}
}

// TestKillChild is the process that TestKill9 kills; alone it does nothing.
func TestKillChild(t *testing.T) {
	root, at := os.Getenv("KILL_ROOT"), os.Getenv("KILL_AT")
	if root == "" {
		t.Skip("run by TestKill9")
	}
	l := labIn(t, root)
	seen := 0
	l.move(func(step string) error {
		if step == at {
			// The second chunk: the first 8 MiB are written by then.
			if seen++; step != "chunk" || seen == 2 {
				_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
				time.Sleep(time.Minute)
			}
		}
		return nil
	})
	t.Fatal("not killed")
}

// A real kill -9, in the middle of a copy and at the steps after it.
func TestKill9(t *testing.T) {
	content := strings.Repeat("0123456789abcdef", 3<<19) // 24 MiB: three chunks
	for _, at := range []string{"chunk", "linked0", "synced", "removed0"} {
		t.Run(at, func(t *testing.T) {
			l := newLab(t)
			pair(l, content)
			cmd := exec.Command(os.Args[0], "-test.run=^TestKillChild$")
			cmd.Env = append(os.Environ(), "KILL_ROOT="+l.root, "KILL_AT="+at)
			out, err := cmd.CombinedOutput()
			var ex *exec.ExitError
			if !errors.As(err, &ex) || ex.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
				t.Fatalf("child was not killed: %v\n%s", err, out)
			}
			if at == "chunk" {
				part, err := filepath.Glob(l.p(disk1 + "d/" + tmpPrefix + "*"))
				l.must(err)
				if len(part) != 1 {
					t.Fatalf("no half-made copy to recover: %v", part)
				}
				if got := stat(t, part[0]).Blocks * 512; got == 0 {
					t.Error("nothing was written before the kill")
				}
				l.gone(disk1 + "d/f")
			}
			complete(l, content)
			finished(l, content)
		})
	}
}

func killedAfterCopy(l *lab) {
	l.move(func(step string) error {
		if step == "synced" {
			return errKilled
		}
		return nil
	})
}

// If the source changed between the cut and the next run, both are kept.
func TestRecoveryKeepsAChangedSource(t *testing.T) {
	l := newLab(t)
	l.write(fast+"f", "old")
	killedAfterCopy(l)
	l.write(fast+"f", "newer")
	s := l.move(nil)
	if len(s.Conflicts) != 1 {
		t.Fatalf("%+v", s)
	}
	l.has(fast+"f", "newer")
	l.has(disk1+"f", "old")
	l.noLeftovers()
}

// New rights on the source after the cut are not lost either.
func TestRecoveryKeepsNewRights(t *testing.T) {
	l := newLab(t)
	l.write(fast+"f", "x")
	killedAfterCopy(l)
	l.must(os.Chmod(l.p(fast+"f"), 0o600))
	s := l.move(nil)
	if len(s.Conflicts) != 1 || stat(t, l.p(fast+"f")).Mode&0o777 != 0o600 {
		t.Fatalf("%+v", s)
	}
}

// A source that a program has open after the cut is not removed.
func TestRecoveryLeavesAnOpenSource(t *testing.T) {
	l := newLab(t)
	l.write(fast+"f", "x")
	killedAfterCopy(l)
	held, err := os.OpenFile(l.p(fast+"f"), os.O_APPEND|os.O_WRONLY, 0)
	l.must(err)
	cmd := exec.Command("sleep", "20")
	cmd.Stdout = held
	l.must(cmd.Start())
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	l.must(held.Close())
	s := l.move(nil)
	if s.Moved != 0 || len(s.Skipped) != 1 {
		t.Fatalf("%+v", s)
	}
	l.has(fast+"f", "x")
	l.gone(disk1 + "f")
	l.noLeftovers()
}

// Recovery must not forget a record because a pool is away.
func TestRecoveryWaitsForThePool(t *testing.T) {
	l := newLab(t)
	l.write(fast+"f", "x")
	killedAfterCopy(l)
	l.must(os.Rename(l.p("mergerfs/slow/disk1"), l.p("away")))
	l.mkdir("mergerfs/slow/disk1")
	delete(l.host.mounts, l.p("mergerfs/slow/disk1"))
	if _, err := Run(context.Background(), l.o, l.rt); err == nil || !strings.Contains(err.Error(), "not both on mounted pools") {
		t.Fatalf("%v", err)
	}
	l.has(fast+"f", "x")
	l.must(os.Remove(l.p("mergerfs/slow/disk1")))
	l.must(os.Rename(l.p("away"), l.p("mergerfs/slow/disk1")))
	l.host.mounts[l.p("mergerfs/slow/disk1")] = "xfs"
	l.move(nil)
	l.has(disk1+"f", "x")
	l.gone(fast + "f")
	l.noLeftovers()
}

// The settings may change between the cut and the next run.
func TestRecoveryAfterTheMoveWasRemoved(t *testing.T) {
	l := newLab(t)
	l.write(fast+"f", "x")
	killedAfterCopy(l)
	l.o.Settings.Moves = nil
	l.move(nil)
	l.has(disk1+"f", "x")
	l.gone(fast + "f")
	l.noLeftovers()
}

// If the removal cannot be synced, the record stays for the next run.
func TestFailedSyncKeepsTheRecord(t *testing.T) {
	l := newLab(t)
	l.write(fast+"f", "x")
	s := l.move(func(step string) error {
		if step == "removed" {
			return errors.New("made-up input/output error")
		}
		return nil
	})
	if len(s.Failed) != 1 {
		t.Fatalf("%+v", s)
	}
	if files, _ := filepath.Glob(l.p("mnt/fast/" + StateDir + "/journal*")); len(files) != 1 {
		t.Fatal("record not kept")
	}
	l.move(nil)
	l.has(disk1+"f", "x")
	l.noLeftovers()
}

func TestNotMounted(t *testing.T) {
	for _, away := range []string{"mnt/fast", "mnt/slow", "mergerfs/slow/disk2"} {
		t.Run(away, func(t *testing.T) {
			l := newLab(t)
			l.write(fast+"f", "x")
			delete(l.host.mounts, l.p(away))
			for _, err := range []error{
				func() error { _, err := Run(context.Background(), l.o, l.rt); return err }(),
				func() error { _, err := MovePlan(l.o); return err }(),
			} {
				if err == nil || !strings.Contains(err.Error(), "not mounted") {
					t.Errorf("%v", err)
				}
			}
			l.has(fast+"f", "x")
			l.gone(disk1 + "f")
		})
	}
	l := newLab(t)
	l.o.Settings.Moves[0].To = "gone"
	if _, err := MovePlan(l.o); err == nil || !strings.Contains(err.Error(), "no pool named") {
		t.Errorf("%v", err)
	}
}

func TestUnmountedDuringRun(t *testing.T) {
	l := newLab(t)
	l.write(fast+"f", "x")
	s := l.move(func(step string) error {
		if step == "journal" {
			delete(l.host.mounts, l.p("mergerfs/slow/disk1"))
		}
		return nil
	})
	if s.Moved != 0 || len(s.Failed) != 1 || !strings.Contains(s.Failed[0].Reason, "no longer mounted") {
		t.Fatalf("%+v", s)
	}
	l.has(fast+"f", "x")
	l.gone("mergerfs/slow/disk1/media")
}

// An empty folder is moved too, and must not be made under a lost mount.
func TestUnmountedEmptyFolder(t *testing.T) {
	l := newLab(t)
	l.mkdir(fast + "empty")
	p, err := MovePlan(l.o)
	l.must(err)
	if len(p.Items) != 1 {
		t.Fatalf("%+v", p)
	}
	delete(l.host.mounts, p.Items[0].To.Path)
	s := execute(context.Background(), &l.o, l.rt, "mover", p, nil)
	if s.Moved != 0 || len(s.Failed) != 1 {
		t.Fatalf("%+v", s)
	}
	if _, err := os.Stat(l.p(fast + "empty")); err != nil {
		t.Error("the source folder went:", err)
	}
}

func TestOneRunAtATime(t *testing.T) {
	l := newLab(t)
	l.write(fast+"f", "x")
	release, err := l.rt.Lock()
	l.must(err)
	defer release()
	if _, err := Run(context.Background(), l.o, l.rt); err == nil || !strings.Contains(err.Error(), "going on") {
		t.Errorf("second run: %v", err)
	}
	l.has(fast+"f", "x")
}

func TestSignalStops(t *testing.T) {
	l := newLab(t)
	l.write(fast+"f", "x")
	ctx, cancel := context.WithCancel(context.Background())
	s, err := move(ctx, l.o, l.rt, func(step string) error {
		if step == "created" {
			cancel()
		}
		return nil
	})
	l.must(err)
	if !s.Stopped || s.Moved != 0 {
		t.Fatalf("%+v", s)
	}
	l.has(fast+"f", "x")
	l.gone(disk1 + "f")
	l.noLeftovers()
}

func TestHardLinkOutsideTheFolderStays(t *testing.T) {
	l := newLab(t)
	l.write(fast+"f", "x")
	l.mkdir("mnt/fast/other")
	l.must(os.Link(l.p(fast+"f"), l.p("mnt/fast/other/f")))
	s := l.move(nil)
	if s.Moved != 0 || len(s.Skipped) != 1 || !strings.Contains(s.Skipped[0].Reason, "hard link") {
		t.Fatalf("%+v", s)
	}
	l.has(fast+"f", "x")
}

func TestNestedFolderAndLinks(t *testing.T) {
	l := newLab(t)
	l.o.Settings.Moves[0].Folder = "media/films"
	l.write(fast+"films/a/f", "x")
	l.write(fast+"not-mine", "y")
	l.move(nil)
	l.has(disk1+"films/a/f", "x")
	l.has(fast+"not-mine", "y")
	l.gone(fast + "films/a")
	if _, err := os.Stat(l.p(fast + "films")); err != nil {
		t.Error("the folder of the move must stay:", err)
	}
	// A link as folder, or on the way to it, on either side.
	l.mkdir("outside/films")
	l.write("outside/films/secret", "s")
	for _, at := range []string{"mnt/fast/media", "mergerfs/slow/disk2/media"} {
		l.must(os.RemoveAll(l.p(at)))
		l.must(os.Symlink(l.p("outside"), l.p(at)))
		if _, err := Run(context.Background(), l.o, l.rt); err == nil || !strings.Contains(err.Error(), "link or a file") {
			t.Errorf("%s: %v", at, err)
		}
		l.must(os.Remove(l.p(at)))
		l.mkdir(at)
	}
	l.has("outside/films/secret", "s")
}

func TestOtherFileSystemInTheFolderStays(t *testing.T) {
	l := newLab(t)
	l.write(fast+"f", "x")
	l.write(fast+"dataset/f", "y")
	l.host.mounts[l.p(fast+"dataset")] = "zfs"
	s := l.move(nil)
	if s.Moved != 1 || len(s.Skipped) != 1 {
		t.Fatalf("%+v", s)
	}
	l.has(fast+"dataset/f", "y")
}

func TestZFSPool(t *testing.T) {
	l := newLab(t)
	l.mkdir("mnt/tank")
	l.host.mounts[l.p("mnt/tank")] = "zfs"
	l.o.Settings.Moves[0].To = "tank"
	l.write(fast+"f", "x")
	l.move(nil)
	l.has("mnt/tank/media/f", "x")
}

func TestLevelsAgeExcludeAndRoom(t *testing.T) {
	l := newLab(t)
	l.write(fast+"old/f", "1")
	l.write(fast+"new", "2")
	l.write(fast+"keep/f", "3")
	past := time.Now().Add(-48 * time.Hour)
	for _, f := range []string{"old/f", "keep/f"} {
		l.must(os.Chtimes(l.p(fast+f), past, past))
	}
	m := &l.o.Settings.Moves[0]
	m.Start = 80 // the fake pool is 50 % full
	if s := l.move(nil); s.Moved != 0 || len(s.Warnings) == 0 {
		t.Fatalf("under the start level: %+v", s)
	}
	m.Start, m.Stop = 40, 50
	if s := l.move(nil); s.Moved != 0 {
		t.Fatalf("already down to the stop level: %+v", s)
	}
	m.Stop, m.MinAge, m.Exclude = 0, 24, []string{"media/keep/"}
	if s := l.move(nil); s.Moved != 1 {
		t.Fatalf("%+v", s)
	}
	l.has(disk1+"old/f", "1")
	l.has(fast+"new", "2")
	l.has(fast+"keep/f", "3")
	m.MinAge, m.Exclude = 0, nil
	l.o.Settings.KeepFree = 2
	l.host.free[l.p("mergerfs/slow/disk1")] = 1 << 30
	l.host.free[l.p("mergerfs/slow/disk2")] = 1 << 30
	if s := l.move(nil); s.Moved != 0 || len(s.NoSpace) != 2 {
		t.Fatalf("no room: %+v", s)
	}
	l.host.free[l.p("mergerfs/slow/disk2")] = 3 << 30
	if s := l.move(nil); s.Moved != 2 {
		t.Fatalf("control: %+v", s)
	}
	l.has(disk2+"new", "2")
}

// Two moves from one pool stop at the level together, not each on its own.
func TestStopLevelAcrossMoves(t *testing.T) {
	l := newLab(t)
	l.write(fast+"f", strings.Repeat("x", 4096))
	l.write("mnt/fast/other/f", strings.Repeat("y", 4096))
	size := uint64(1 << 20)
	l.host.free[l.p("mnt/fast")] = size/2 - 2048 // just over half full
	l.o.Host = sized{l.host, l.p("mnt/fast"), size}
	l.o.Settings.Moves[0].Stop = 50
	l.o.Settings.Moves = append(l.o.Settings.Moves, Move{From: "fast", To: "slow", Folder: "other", Stop: 50})
	p, err := MovePlan(l.o)
	l.must(err)
	if p.Files != 1 || len(p.Skipped) != 1 {
		t.Fatalf("%+v", p)
	}
}

// sized gives one folder a size of its own.
type sized struct {
	fake
	at   string
	size uint64
}

func (s sized) Usage(p string) (uint64, uint64, bool, error) {
	size, free, ro, err := s.fake.Usage(p)
	if p == s.at {
		size = s.size
	}
	return size, free, ro, err
}

func TestMissingFolderIsSaid(t *testing.T) {
	l := newLab(t)
	l.o.Settings.Moves[0].Folder = "nothing"
	p, err := MovePlan(l.o)
	l.must(err)
	if len(p.Items) != 0 || len(p.Warnings) != 1 {
		t.Fatalf("%+v", p)
	}
}

func TestSettingsRefusals(t *testing.T) {
	good := Move{From: "fast", To: "slow", Folder: "media"}
	for name, moves := range map[string][]Move{
		"same pool":    {{From: "fast", To: "fast", Folder: "m"}},
		"whole pool":   {{From: "fast", To: "slow", Folder: ""}},
		"dot":          {{From: "fast", To: "slow", Folder: "."}},
		"up":           {{From: "fast", To: "slow", Folder: "../x"}},
		"up inside":    {{From: "fast", To: "slow", Folder: "a/../.."}},
		"absolute":     {{From: "fast", To: "slow", Folder: "/mnt/fast/m"}},
		"slash":        {{From: "fast", To: "slow", Folder: "m/"}},
		"own folder":   {{From: "fast", To: "slow", Folder: StateDir}},
		"pool path":    {{From: "../fast", To: "slow", Folder: "m"}},
		"no pool":      {{From: "", To: "slow", Folder: "m"}},
		"percent":      {{From: "fast", To: "slow", Folder: "m", Stop: 101}},
		"age":          {{From: "fast", To: "slow", Folder: "m", MinAge: -1}},
		"pattern":      {{From: "fast", To: "slow", Folder: "m", Exclude: []string{"["}}},
		"twice":        {good, {From: "fast", To: "other", Folder: "media/a"}},
		"round":        {good, {From: "slow", To: "fast", Folder: "media"}},
		"round nested": {good, {From: "slow", To: "other", Folder: "media/a"}},
	} {
		s := DefaultSettings()
		s.Moves = moves
		if err := s.Check(); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	s := DefaultSettings()
	s.Moves = []Move{good, {From: "fast", To: "slow", Folder: "media2"}}
	if err := s.Check(); err != nil {
		t.Error(err)
	}
	file := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(file, []byte(`{"moves":[{"from":"fast","to":"slow","folder":"m","min_age_hour":9}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadSettings(file); err == nil {
		t.Error("a misspelled rule was passed over")
	}
}

func TestParityBusy(t *testing.T) {
	l := newLab(t)
	l.write("pools.json", strings.Replace(poolList, `"mergerfs"`, `"nonraid"`, 1))
	l.o.Proc = l.p("proc")
	l.write("proc/nmdstat", "mdState=STARTED\nmdResyncPos=0\n")
	busy, err := ParityBusy(l.o)
	l.must(err)
	if busy {
		t.Error("idle array is busy")
	}
	l.write("proc/nmdstat", "mdResyncPos=12345\n")
	if busy, _ = ParityBusy(l.o); !busy {
		t.Error("a check was not seen")
	}
}

func TestMountTable(t *testing.T) {
	table := "36 25 8:1 / /mnt/disk\\0401 rw shared:1 - xfs /dev/sda1 rw\n37 25 8:2 / /mnt/tank rw - zfs tank rw\n"
	got, err := mountTable(bytes.NewBufferString(table))
	if err != nil || len(got) != 2 || got["/mnt/disk 1"] != "xfs" || got["/mnt/tank"] != "zfs" {
		t.Errorf("%v %v", got, err)
	}
	real, err := Linux{}.Mounted("/proc")
	if err != nil || !real {
		t.Error("/proc is not seen as mounted", err)
	}
}

// A target folder's default ACL must not give a moved file more access.
func TestNoInheritedACL(t *testing.T) {
	l := newLab(t)
	l.write(fast+"f", "x")
	// owner rwx, user 1001 rwx, group r-x, mask rwx, others r-x
	acl := []byte{2, 0, 0, 0}
	for _, e := range [][3]uint32{{1, 7, ^uint32(0)}, {2, 7, 1001}, {4, 5, ^uint32(0)}, {0x10, 7, ^uint32(0)}, {0x20, 5, ^uint32(0)}} {
		acl = binary.LittleEndian.AppendUint16(acl, uint16(e[0]))
		acl = binary.LittleEndian.AppendUint16(acl, uint16(e[1]))
		acl = binary.LittleEndian.AppendUint32(acl, e[2])
	}
	for _, d := range []string{disk1, disk2} {
		l.mkdir(d)
		if err := syscall.Setxattr(l.p(d), "system.posix_acl_default", acl, 0); err != nil {
			t.Skip("no ACLs here:", err)
		}
	}
	mode := stat(t, l.p(fast+"f")).Mode
	if s := l.move(nil); s.Moved != 1 {
		t.Fatalf("%+v", s)
	}
	f := disk1 + "f"
	if _, err := syscall.Getxattr(l.p(f), "system.posix_acl_access", make([]byte, 256)); !errors.Is(err, syscall.ENODATA) {
		t.Error("the file gained an ACL:", err)
	}
	if got := stat(t, l.p(f)).Mode; got != mode {
		t.Errorf("mode %o, want %o", got, mode)
	}
}

func TestSpecialFilesStay(t *testing.T) {
	l := newLab(t)
	l.write(fast+"f", "x")
	l.must(syscall.Mkfifo(l.p(fast+"pipe"), 0o644))
	s := l.move(nil)
	if s.Moved != 1 || len(s.Skipped) != 1 {
		t.Fatalf("%+v", s)
	}
	if _, err := os.Lstat(l.p(fast + "pipe")); err != nil {
		t.Error(err)
	}
	l.gone(disk1 + "pipe")
}

// A copy that reads back differently is thrown away and the source stays.
func TestBadCopyIsNotTrusted(t *testing.T) {
	l := newLab(t)
	l.write(fast+"f", "good content")
	spoiled := false
	s := l.move(func(step string) error {
		if step == "verify" {
			tmp, err := filepath.Glob(filepath.Join(l.root, "mergerfs/slow/disk*/media", tmpPrefix+"*"))
			if err != nil || len(tmp) != 1 {
				t.Fatal(tmp, err)
			}
			l.must(os.WriteFile(tmp[0], []byte("bad! content"), 0o600))
			spoiled = true
		}
		return nil
	})
	if !spoiled || s.Moved != 0 || len(s.Failed) != 1 || !strings.Contains(s.Failed[0].Reason, "differs") {
		t.Fatalf("%+v", s)
	}
	l.has(fast+"f", "good content")
	l.gone(disk1 + "f")
	l.gone(disk2 + "f")
	l.noLeftovers()
}

// Another mover's unfinished work stays where that mover looks for it.
func TestOtherMoversWorkStays(t *testing.T) {
	l := newLab(t)
	l.write(fast+"a/.array-mv~12-0-1", "half")
	l.write(fast+"a/.array-mover/journal", "{}")
	l.write(fast+"a/.array-movers", "an ordinary file")
	l.write(fast+"a/film", "whole")
	l.move(nil)
	l.has(fast+"a/.array-mv~12-0-1", "half")
	l.has(fast+"a/.array-mover/journal", "{}")
	l.gone(fast + "a/.array-movers")
	l.gone(fast + "a/film")
}
