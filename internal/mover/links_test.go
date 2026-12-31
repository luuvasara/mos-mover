package mover

import (
	"context"
	"os"
	"strings"
	"syscall"
	"testing"
)

// group makes one file with three names in three folders of the move.
func group(l *lab) []string {
	names := []string{"a/f", "b/g", "c/d/h"}
	l.write(fast+names[0], "mine")
	for _, n := range names[1:] {
		l.mkdir(fast + n[:strings.LastIndex(n, "/")])
		l.must(os.Link(l.p(fast+names[0]), l.p(fast+n)))
	}
	return names
}

// together says that all names are one file below dir, and that none is below
// other.
func together(l *lab, dir, other string, names []string) {
	l.t.Helper()
	var ino uint64
	for _, n := range names {
		var st syscall.Stat_t
		if err := syscall.Lstat(l.p(dir+n), &st); err != nil {
			l.t.Errorf("%s%s: %v", dir, n, err)
			continue
		}
		if ino != 0 && st.Ino != ino || uint64(st.Nlink) != uint64(len(names)) {
			l.t.Errorf("%s%s: not one file with %d names (inode %d and %d, %d names)", dir, n, len(names), ino, st.Ino, st.Nlink)
		}
		ino = st.Ino
		l.gone(other + n)
	}
}

func TestHardLinksInSeveralFolders(t *testing.T) {
	l := newLab(t)
	l.host.free[l.p("mergerfs/slow/disk2")] = 1 << 39
	names := group(l)
	s := l.move(nil)
	if s.Moved != 1 || len(s.Failed) != 0 {
		t.Fatalf("%+v", s)
	}
	together(l, disk1, fast, names)
	for _, n := range names {
		l.gone(disk2 + n)
	}
	l.noLeftovers()
}

// A writer comes when one name is already removed: the names must not end up on
// two disks.
func TestWriterBetweenNames(t *testing.T) {
	for _, at := range []string{"removed0", "removed1"} {
		t.Run(at, func(t *testing.T) {
			l := newLab(t)
			names := group(l)
			hit := false
			s := l.move(func(step string) error {
				if step == at {
					hit = true
					f, err := os.OpenFile(l.p(fast+names[2]), os.O_WRONLY|syscall.O_NONBLOCK, 0)
					if err == nil {
						f.Close()
						t.Skip("no file leases here")
					}
				}
				return nil
			})
			if !hit {
				t.Fatal("step never reached")
			}
			if s.Moved != 0 || len(s.Skipped) != 1 {
				t.Errorf("%+v", s)
			}
			together(l, fast, disk1, names)
			l.noLeftovers()
		})
	}
}

func TestOneNameReplacedBetweenNames(t *testing.T) {
	l := newLab(t)
	names := group(l)
	l.write("other", "new work")
	l.move(func(step string) error {
		if step == "removed0" {
			l.must(os.Rename(l.p("other"), l.p(fast+names[1])))
		}
		return nil
	})
	l.has(fast+names[1], "new work")
	together(l, fast, disk1, []string{names[0], names[2]})
	l.gone(disk1 + names[1])
	l.noLeftovers()
}

// Cut off between two names, and a program has the file open at the next run.
func TestCutBetweenNamesThenOpen(t *testing.T) {
	l := newLab(t)
	names := group(l)
	l.move(func(step string) error {
		if step == "removed0" {
			return errKilled
		}
		return nil
	})
	l.gone(fast + names[0])
	f, err := os.Open(l.p(fast + names[2]))
	l.must(err)
	defer f.Close()
	_, err = Run(context.Background(), l.o, l.rt)
	l.must(err)
	together(l, fast, disk1, names)
	l.noLeftovers()
}

// Whatever keeps one name keeps them all, and the report names them.
func TestKeptGroupIsNamed(t *testing.T) {
	for why, c := range map[string]struct {
		make func(l *lab)
		list func(s *Summary) []Note
	}{
		"excluded": {func(l *lab) { l.o.Settings.Moves[0].Exclude = []string{"media/c"} }, func(s *Summary) []Note { return s.Skipped }},
		"conflict": {func(l *lab) { l.write(disk2+"b/g", "theirs") }, func(s *Summary) []Note { return s.Conflicts }},
		"no room": {func(l *lab) {
			l.host.free[l.p("mergerfs/slow/disk1")], l.host.free[l.p("mergerfs/slow/disk2")] = 1, 1
		}, func(s *Summary) []Note { return s.NoSpace }},
		"outside": {func(l *lab) { l.must(os.Link(l.p(fast+"a/f"), l.p("mnt/fast/elsewhere"))) }, func(s *Summary) []Note { return s.Skipped }},
	} {
		t.Run(why, func(t *testing.T) {
			l := newLab(t)
			names := group(l)
			c.make(l)
			s := l.move(nil)
			list := c.list(s)
			if s.Moved != 0 || len(list) != 1 {
				t.Fatalf("%+v", s)
			}
			for _, n := range names {
				l.has(fast+n, "mine")
				if !strings.Contains(list[0].Path+list[0].Reason, "media/"+n) {
					t.Errorf("%s is not named: %+v", n, list[0])
				}
			}
		})
	}
}

// A writer comes while the next run finishes what was cut off between names.
func TestWriterDuringRecoveryBetweenNames(t *testing.T) {
	l := newLab(t)
	names := group(l)
	l.move(func(step string) error {
		if step == "removed0" {
			return errKilled
		}
		return nil
	})
	came := false
	recoveryCompared = func(string) {
		came = true
		if f, err := os.OpenFile(l.p(fast+names[2]), os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			f.Close()
			t.Skip("no file leases here")
		}
	}
	defer func() { recoveryCompared = func(string) {} }()
	_, err := Run(context.Background(), l.o, l.rt)
	l.must(err)
	if !came {
		t.Fatal("never compared")
	}
	// The same run plans anew, with the group whole again, and moves it.
	together(l, disk1, fast, names)
	l.noLeftovers()
}
