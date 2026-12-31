package mover

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// run a plan made before the change.
func (l *lab) after(change func()) *Summary {
	l.t.Helper()
	p, err := MovePlan(l.o)
	l.must(err)
	change()
	return execute(context.Background(), &l.o, l.rt, "mover", p, nil)
}

func TestNameAddedSinceThePlan(t *testing.T) {
	l := newLab(t)
	l.write(fast+"f", "x")
	s := l.after(func() { l.must(os.Link(l.p(fast+"f"), l.p("mnt/fast/elsewhere"))) })
	if s.Moved != 0 || len(s.Skipped) != 1 {
		t.Errorf("%+v", s)
	}
	l.has(fast+"f", "x")
}

func TestGrownSinceThePlan(t *testing.T) {
	l := newLab(t)
	l.write(fast+"f", "x")
	s := l.after(func() { l.write(fast+"f", big) })
	if s.Moved != 0 || len(s.Skipped) != 1 {
		t.Errorf("%+v", s)
	}
	l.has(fast+"f", big)
}

func TestWrittenUnderItsNewName(t *testing.T) {
	l := newLab(t)
	l.write(fast+"f", "old")
	hit := false
	l.move(func(step string) error {
		if step == "synced" {
			hit = true
			l.write(disk1+"f", "newer words")
			l.must(os.Chmod(l.p(fast+"f"), 0o600))
		}
		return nil
	})
	if !hit {
		t.Fatal("step never reached")
	}
	l.has(disk1+"f", "newer words")
	l.has(fast+"f", "old")
}

func TestAttributeChangedBeforeRecovery(t *testing.T) {
	l := interrupted(t)
	l.must(syscall.Setxattr(l.p(fast+"d/f"), "user.late", []byte("1"), 0))
	_, err := Run(context.Background(), l.o, l.rt)
	l.must(err)
	l.has(fast+"d/f", "mine")
}

// Between the comparison and the removal the source is leased: a writer who
// comes then is noticed, and the source stays.
func TestWriterDuringRecovery(t *testing.T) {
	l := interrupted(t)
	came := false
	recoveryCompared = func(path string) {
		came = true
		if f, err := os.OpenFile(l.p(fast+"d/f"), os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			_, err = f.WriteString("late")
			l.must(err)
			l.must(f.Close())
		}
	}
	defer func() { recoveryCompared = func(string) {} }()
	_, err := Run(context.Background(), l.o, l.rt)
	l.must(err)
	if !came {
		t.Fatal("never compared")
	}
	if _, err := os.Stat(l.p(fast + "d/f")); err != nil {
		t.Error("the source is gone:", err)
	}
}

func TestRecoveredIsInTheStatus(t *testing.T) {
	l := interrupted(t)
	s := l.move(nil)
	st, err := l.rt.Status()
	l.must(err)
	if len(s.Recovered) == 0 || len(st.Summary.Recovered) != len(s.Recovered) {
		t.Errorf("run said %q, status says %q", s.Recovered, st.Summary.Recovered)
	}
}

func TestSettingsWithATail(t *testing.T) {
	l := newLab(t)
	l.write("settings.json", `{"moves":[]} and more`)
	if _, err := ReadSettings(l.p("settings.json")); err == nil || !strings.Contains(err.Error(), "after the settings") {
		t.Errorf("%v", err)
	}
	s := DefaultSettings()
	s.Moves = []Move{{From: "fast", To: "slow", Folder: "media", MinAge: 2562048}}
	if s.Check() == nil {
		t.Error("an age past what a duration holds was taken")
	}
}

// tmpOf finds the copy under its temporary name.
func (l *lab) tmpOf(dir string) string {
	l.t.Helper()
	found, err := filepath.Glob(l.p(dir + tmpPrefix + "[0-9]*"))
	l.must(err)
	if len(found) != 1 {
		l.t.Fatalf("temporary names: %v", found)
	}
	return found[0]
}

func TestTemporaryNameTaken(t *testing.T) {
	l := newLab(t)
	l.write(fast+"d/f", "mine")
	l.write("other", "unverified")
	hit := false
	l.move(func(step string) error {
		if step == "copied" {
			hit = true
			l.must(os.Rename(l.p("other"), l.tmpOf(disk1+"d/")))
		}
		return nil
	})
	if !hit {
		t.Fatal("step never reached")
	}
	l.has(fast+"d/f", "mine")
}

func TestSecondNameReplacedDuringRemoval(t *testing.T) {
	l := newLab(t)
	l.write(fast+"a/f", "mine")
	l.mkdir(fast + "b")
	l.must(os.Link(l.p(fast+"a/f"), l.p(fast+"b/g")))
	l.write("other", "new work")
	hit := false
	l.move(func(step string) error {
		if step == "removed0" {
			hit = true
			l.must(os.Rename(l.p("other"), l.p(fast+"b/g")))
		}
		return nil
	})
	if !hit {
		t.Fatal("step never reached")
	}
	l.has(fast+"b/g", "new work")
}

func TestNameAddedBeforeRecovery(t *testing.T) {
	l := interrupted(t)
	l.must(os.Link(l.p(fast+"d/f"), l.p(fast+"elsewhere")))
	_, err := Run(context.Background(), l.o, l.rt)
	l.must(err)
	l.has(fast+"d/f", "mine")
}

// An edit that keeps size and time is still seen.
func TestEditedUnderItsNewNameKeepingTime(t *testing.T) {
	l := newLab(t)
	l.write(fast+"f", "old")
	hit := false
	l.move(func(step string) error {
		if step == "synced" {
			hit = true
			was := stat(t, l.p(disk1+"f")).Mtim
			l.write(disk1+"f", "new")
			l.must(os.Chtimes(l.p(disk1+"f"), time.Now(), time.Unix(was.Unix())))
			l.must(os.Chmod(l.p(fast+"f"), 0o600))
		}
		return nil
	})
	if !hit {
		t.Fatal("step never reached")
	}
	l.has(disk1+"f", "new")
}

func TestRecordStaysWhenTheCleanUpFails(t *testing.T) {
	l := newLab(t)
	l.write(fast+"d/f", "mine")
	hit := false
	l.move(func(step string) error {
		if step == "synced" {
			hit = true
			tmp := l.tmpOf(disk1 + "d/")
			l.must(os.Remove(tmp))
			l.must(os.MkdirAll(tmp+"/in-the-way", 0o700))
			l.must(os.Chmod(l.p(fast+"d/f"), 0o600))
		}
		return nil
	})
	if !hit {
		t.Fatal("step never reached")
	}
	found, err := filepath.Glob(l.p("mnt/fast/" + StateDir + "/journal*.json"))
	l.must(err)
	if len(found) != 1 || stat(t, found[0]).Size == 0 {
		t.Errorf("the record is gone: %v", found)
	}
}

// A lease that was refused for one name must be asked for again at the next.
func TestRefusedLeaseIsNotReused(t *testing.T) {
	l := newLab(t)
	l.write(fast+"d/a", "mine")
	l.must(os.Link(l.p(fast+"d/a"), l.p(fast+"d/b")))
	l.must(os.Link(l.p(fast+"d/a"), l.p(fast+"d/c")))
	hit := false
	l.move(func(step string) error {
		if step == "removed0" {
			hit = true
			return errKilled
		}
		return nil
	})
	if !hit {
		t.Fatal("step never reached")
	}
	w, err := os.OpenFile(l.p(fast+"d/b"), os.O_WRONLY, 0)
	l.must(err)
	defer w.Close()
	// An empty /proc: the writer came after the list of open files was read.
	_, _, err = Recover([]string{l.p("mnt/fast"), l.p("mergerfs/slow/disk1"), l.p("mergerfs/slow/disk2")}, t.TempDir(), "/sys")
	l.must(err)
	l.has(fast+"d/b", "mine")
	l.has(fast+"d/c", "mine")
}

func TestEditedUnderTheFirstOfTwoNewNames(t *testing.T) {
	l := newLab(t)
	l.write(fast+"d/f", "old")
	l.must(os.Link(l.p(fast+"d/f"), l.p(fast+"d/g")))
	hit := false
	l.move(func(step string) error {
		switch step {
		case "linked0":
			hit = true
			time.Sleep(20 * time.Millisecond)
			l.write(disk1+"d/f", "newer words")
		case "synced":
			l.must(os.Chmod(l.p(fast+"d/f"), 0o600))
		}
		return nil
	})
	if !hit {
		t.Fatal("step never reached")
	}
	l.has(disk1+"d/f", "newer words")
}

func TestRecordStaysWhenTheLastRemovalFails(t *testing.T) {
	l := newLab(t)
	l.write(fast+"d/f", "mine")
	hit := false
	l.move(func(step string) error {
		if step == "synced" {
			hit = true
			tmp := l.tmpOf(disk1 + "d/")
			l.must(os.Remove(tmp))
			l.must(os.MkdirAll(tmp+"/in-the-way", 0o700))
		}
		return nil
	})
	if !hit {
		t.Fatal("step never reached")
	}
	found, err := filepath.Glob(l.p("mnt/fast/" + StateDir + "/journal*.json"))
	l.must(err)
	if len(found) != 1 || stat(t, found[0]).Size == 0 {
		t.Errorf("the record is gone: %v", found)
	}
}

func TestCopyReplacedBeforeTheSourceGoes(t *testing.T) {
	l := newLab(t)
	l.write(fast+"d/f", "mine")
	hit := false
	l.move(func(step string) error {
		if step == "synced" {
			hit = true
			l.must(os.Remove(l.p(disk1 + "d/f")))
			l.write(disk1+"d/f", "someone else")
		}
		return nil
	})
	if !hit {
		t.Fatal("step never reached")
	}
	l.has(fast+"d/f", "mine")
	l.has(disk1+"d/f", "someone else")
}

func TestWriterBetweenTwoNames(t *testing.T) {
	l := newLab(t)
	l.write(fast+"d/a", "mine")
	l.must(os.Link(l.p(fast+"d/a"), l.p(fast+"d/b")))
	hit := false
	l.move(func(step string) error {
		if step == "removed0" {
			hit = true
			// Refused while the mover holds the file, but the mover hears of it.
			if f, err := os.OpenFile(l.p(fast+"d/b"), os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
				l.must(f.Close())
			}
		}
		return nil
	})
	if !hit {
		t.Fatal("step never reached")
	}
	l.has(fast+"d/b", "mine")
}

func TestModeChangedDuringRecovery(t *testing.T) {
	l := interrupted(t)
	came := false
	recoveryCompared = func(string) {
		came = true
		time.Sleep(20 * time.Millisecond)
		l.must(os.Chmod(l.p(fast+"d/f"), 0o600))
	}
	defer func() { recoveryCompared = func(string) {} }()
	_, err := Run(context.Background(), l.o, l.rt)
	l.must(err)
	if !came {
		t.Fatal("never compared")
	}
	l.has(fast+"d/f", "mine")
}
