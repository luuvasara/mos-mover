package mover

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// swap moves a folder of the lab aside and puts a link to outside in its place,
// as somebody who can write in a share can.
func (l *lab) swap(dir string) {
	l.t.Helper()
	at := l.p(strings.TrimSuffix(dir, "/"))
	l.must(os.Rename(at, at+".old"))
	l.must(os.Symlink(l.p("outside"), at))
}

// keeps checks that the file outside the pools is the one it was.
func (l *lab) keeps(rel, content string, was *syscall.Stat_t) {
	l.t.Helper()
	l.has(rel, content)
	if now := stat(l.t, l.p(rel)); now.Ino != was.Ino || now.Nlink != was.Nlink {
		l.t.Errorf("%s was touched", rel)
	}
}

func (l *lab) outsideHolds(names ...string) {
	l.t.Helper()
	got, err := os.ReadDir(l.p("outside"))
	l.must(err)
	var have []string
	for _, e := range got {
		have = append(have, e.Name())
	}
	if strings.Join(have, " ") != strings.Join(names, " ") {
		l.t.Errorf("outside holds %v, want %v", have, names)
	}
}

func TestSourceFolderSwappedBeforeTheMove(t *testing.T) {
	l := newLab(t)
	l.write(fast+"d/f", "mine")
	l.write("outside/f", "not yours")
	was := stat(t, l.p("outside/f"))
	p, err := MovePlan(l.o)
	l.must(err)
	l.swap(fast + "d")
	s := execute(context.Background(), &l.o, l.rt, "mover", p, nil)
	l.keeps("outside/f", "not yours", was)
	l.gone(disk1 + "d/f")
	l.gone(disk2 + "d/f")
	if s.Moved != 0 || len(s.Failed) != 1 || !strings.Contains(s.Failed[0].Reason, "is a link") || strings.Contains(s.Failed[0].Reason, "/proc/") {
		t.Errorf("%+v", s)
	}
}

// The window between the last comparison and the removal of a second name.
func TestSourceFolderSwappedDuringTheRemoval(t *testing.T) {
	l := newLab(t)
	l.write(fast+"a/f", "mine")
	l.mkdir(fast + "b")
	l.must(os.Link(l.p(fast+"a/f"), l.p(fast+"b/g")))
	l.write("outside/g", "not yours")
	was := stat(t, l.p("outside/g"))
	hit := false
	l.move(func(step string) error {
		if step == "removed0" {
			hit = true
			l.swap(fast + "b")
		}
		return nil
	})
	if !hit {
		t.Fatal("step never reached")
	}
	l.keeps("outside/g", "not yours", was)
}

func TestTargetFolderSwappedDuringTheMove(t *testing.T) {
	for _, at := range []string{"journal", "created", "copied", "synced"} {
		t.Run(at, func(t *testing.T) {
			l := newLab(t)
			l.write(fast+"d/f", "mine")
			l.mkdir(disk1 + "d")
			l.mkdir(disk2)
			l.host.free[l.p("mergerfs/slow/disk2")] = 1
			l.mkdir("outside")
			l.move(func(step string) error {
				if step == at {
					l.swap(disk1 + "d")
				}
				return nil
			})
			l.outsideHolds()
			// The file is in one of its places, whole.
			for _, name := range []string{fast + "d/f", disk1 + "d.old/f"} {
				if b, err := os.ReadFile(l.p(name)); err == nil && string(b) == "mine" {
					return
				}
			}
			t.Error("the file is gone")
		})
	}
}

// interrupted leaves a run that was stopped with d/f copied and linked.
func interrupted(t *testing.T) *lab {
	l := newLab(t)
	l.write(fast+"d/f", "mine")
	hit := false
	l.move(func(step string) error {
		if step == "synced" {
			hit = true
			return errKilled
		}
		return nil
	})
	if !hit {
		t.Fatal("step never reached")
	}
	return l
}

// recovery runs again and wants to be refused with each of the words.
func (l *lab) refused(words ...string) {
	l.t.Helper()
	_, err := Run(context.Background(), l.o, l.rt)
	if err == nil {
		l.t.Error("the run went on")
		return
	}
	for _, w := range words {
		if !strings.Contains(err.Error(), w) || strings.Contains(err.Error(), "/proc/self") {
			l.t.Errorf("want %q in: %v", w, err)
		}
	}
}

func TestSourceFolderSwappedBeforeRecovery(t *testing.T) {
	l := interrupted(t)
	// An exact twin outside: recovery would take it for the source.
	l.write("outside/f", "mine")
	l.must(os.Chtimes(l.p("outside/f"), time.Now(), time.Unix(stat(t, l.p(fast+"d/f")).Mtim.Unix())))
	was := stat(t, l.p("outside/f"))
	l.swap(fast + "d")
	l.refused("is a link")
	l.keeps("outside/f", "mine", was)
}

// forge writes a journal in the source disk's state folder.
func (l *lab) forge(state string, j journal) string {
	l.t.Helper()
	b, err := json.Marshal([]journal{j})
	l.must(err)
	l.must(os.MkdirAll(l.p(state), 0o700))
	file := l.p(state + "/journal0.json")
	l.must(os.WriteFile(file, b, 0o600))
	return file
}

const state = "mnt/fast/" + StateDir

// bait is a record that would have recovery remove the victim: its "copy" is a
// second file like it, linked to the final name.
func (l *lab) bait(victim, tmpName string) journal {
	l.t.Helper()
	l.write(victim, "precious")
	tmp, dst := disk1+tmpName, disk1+"victim"
	l.write(tmp, "precious")
	l.must(os.Chtimes(l.p(tmp), time.Now(), time.Unix(stat(l.t, l.p(victim)).Mtim.Unix())))
	l.must(os.Link(l.p(tmp), l.p(dst)))
	return journal{Tmp: l.p(tmp), Src: []string{l.p(victim)}, Dst: []string{l.p(dst)}}
}

func (l *lab) untouched(victim, file string, words ...string) {
	l.t.Helper()
	l.refused(words...)
	l.has(victim, "precious")
	if _, err := os.Stat(file); err != nil {
		l.t.Error("the journal is gone:", err)
	}
}

func TestJournalOfAnotherUser(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root to give a file away")
	}
	l := newLab(t)
	file := l.forge(state, l.bait(fast+"victim", tmpPrefix+"1-1-0"))
	l.must(os.Chown(file, 1000, 1000))
	l.untouched(fast+"victim", file, "journal0.json", "user 1000", "move it away")
}

func TestJournalOthersCanWrite(t *testing.T) {
	for name, what := range map[string]string{"file": state + "/journal0.json", "folder": state} {
		t.Run(name, func(t *testing.T) {
			l := newLab(t)
			file := l.forge(state, l.bait(fast+"victim", tmpPrefix+"1-1-0"))
			l.must(os.Chmod(l.p(what), 0o777))
			// What a file system without owners shows with an open mount.
			l.untouched(fast+"victim", file, "mode 0777", "exFAT", "umask=022")
		})
	}
}

func TestNoJournalIsWrittenInAFolderOthersCanWrite(t *testing.T) {
	l := newLab(t)
	l.write(fast+"f", "x")
	l.mkdir(state)
	l.must(os.Chmod(l.p(state), 0o777))
	s, err := move(context.Background(), l.o, l.rt, nil)
	l.has(fast+"f", "x")
	if err == nil && (s.Moved != 0 || len(s.Failed) != 1) {
		t.Errorf("%+v", s)
	}
}

func TestStateFolderIsALink(t *testing.T) {
	l := newLab(t)
	l.forge("outside", l.bait(fast+"victim", tmpPrefix+"1-1-0"))
	l.must(os.Symlink(l.p("outside"), l.p(state)))
	l.untouched(fast+"victim", l.p("outside/journal0.json"), "link")
}

// A journal that is a link is neither read, nor, by a new run, written over.
func TestJournalIsALink(t *testing.T) {
	l := newLab(t)
	l.write("outside/precious", "precious")
	l.mkdir(state)
	l.must(os.Chmod(l.p(state), 0o700))
	l.must(os.Symlink(l.p("outside/precious"), l.p(state+"/journal0.json")))
	l.write(fast+"f", "x")
	l.refused("is a link")
	l.has("outside/precious", "precious")
}

func TestJournalNamesAFileOutside(t *testing.T) {
	l := newLab(t)
	l.write("outside/victim", "precious")
	l.mkdir(strings.TrimSuffix(fast, "/"))
	l.must(os.Symlink(l.p("outside"), l.p(fast+"d")))
	tmp, dst := disk1+tmpPrefix+"1-1-0", disk1+"victim"
	l.write(tmp, "precious")
	l.must(os.Chtimes(l.p(tmp), time.Now(), time.Unix(stat(t, l.p("outside/victim")).Mtim.Unix())))
	l.must(os.Link(l.p(tmp), l.p(dst)))
	file := l.forge(state, journal{Tmp: l.p(tmp), Src: []string{filepath.Join(l.p(fast+"d"), "victim")}, Dst: []string{l.p(dst)}})
	l.untouched("outside/victim", file, "is a link")
}

func TestJournalNamesAFileThatIsNotOurs(t *testing.T) {
	l := newLab(t)
	file := l.forge(state, l.bait(fast+"victim", "somebody's file"))
	l.untouched(fast+"victim", file, "temporary files the mover does not make")
	l.has(disk1+"somebody's file", "precious")
}
