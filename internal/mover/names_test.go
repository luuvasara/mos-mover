package mover

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// cut runs a move that stops dead, as at a power cut, at the named step.
func (l *lab) cut(at string) {
	l.t.Helper()
	hit := false
	l.move(func(step string) error {
		if step == at {
			hit = true
			return errKilled
		}
		return nil
	})
	if !hit {
		l.t.Fatal("step never reached: " + at)
	}
}

// Every step after which a power cut leaves something different behind.
var cuts = []string{"journal", "created", "chunk", "copied", "verify", "linked0", "linked1", "synced", "removed0", "removed1", "removed"}

// Names that are not UTF-8, of the file and of its folder, survive the record.
func TestKilledWithNamesThatAreNotUTF8(t *testing.T) {
	const dir, f, g = "d\xe4/", "Bj\xf6rk", "Bj\xf6rk.second"
	for _, at := range cuts {
		t.Run(at, func(t *testing.T) {
			l := newLab(t)
			l.write(fast+dir+f, big)
			l.must(os.Link(l.p(fast+dir+f), l.p(fast+dir+g)))
			l.cut(at)
			s := l.move(nil)
			if len(s.Failed)+len(s.Conflicts) != 0 {
				t.Fatalf("%+v", s)
			}
			for _, n := range []string{f, g} {
				l.has(disk1+dir+n, big)
				l.gone(fast + dir + n)
			}
			l.noLeftovers()
		})
	}
}

// earlier rewrites the record of an interrupted run as earlier versions wrote it.
func (l *lab) earlier() string {
	l.t.Helper()
	file := l.p("mnt/fast/" + StateDir + "/journal1.json")
	b, err := os.ReadFile(file)
	l.must(err)
	var records []journal
	l.must(json.Unmarshal(b, &records))
	type old struct {
		Tmp  string   `json:"tmp"`
		Src  []string `json:"src"`
		Dst  []string `json:"dst"`
		Dirs []string `json:"dirs"`
	}
	var o []old
	for _, j := range records {
		o = append(o, old{j.Tmp, j.Src, j.Dst, j.Dirs})
	}
	b, err = json.Marshal(o)
	l.must(err)
	l.must(os.WriteFile(file, b, 0o600))
	return file
}

func TestRecordOfAnEarlierVersion(t *testing.T) {
	for _, name := range []string{"f", "with \ufffd in it"} {
		for _, at := range []string{"journal", "copied", "linked0", "synced"} {
			t.Run(name+" "+at, func(t *testing.T) {
				l := newLab(t)
				l.write(fast+"d/"+name, "mine")
				l.cut(at)
				l.earlier()
				l.move(nil)
				l.has(disk1+"d/"+name, "mine")
				l.gone(fast + "d/" + name)
				l.noLeftovers()
			})
		}
	}
}

// Such a record does not hold the name: nothing is done, and it is not called
// finished.
func TestRecordOfAnEarlierVersionWithALostName(t *testing.T) {
	for _, at := range []string{"copied", "linked0"} {
		t.Run(at, func(t *testing.T) {
			l := newLab(t)
			l.write(fast+"d/Bj\xf6rk", "mine")
			l.cut(at)
			file := l.earlier()
			before := l.tree()
			_, err := Run(context.Background(), l.o, l.rt)
			if err == nil || !strings.Contains(err.Error(), "not UTF-8") || !strings.Contains(err.Error(), file) {
				t.Fatalf("%v", err)
			}
			if after := l.tree(); after != before {
				t.Errorf("changed:\n%s\n%s", before, after)
			}
		})
	}
}

// A file already under the temporary name stays, also when the power is cut in
// the move of another file of the same batch.
func TestFileUnderTheTemporaryNameStays(t *testing.T) {
	for _, at := range append([]string{""}, "journal", "created", "copied", "linked0", "synced", "removed0", "removed") {
		t.Run("cut "+at, func(t *testing.T) {
			l := newLab(t)
			l.write(fast+"a", "first")
			l.write(fast+"b", "second")
			// The names of this process's first worker, for both files.
			taken := []string{}
			for n := range 2 {
				name := disk1 + fmt.Sprintf("%s%d-1-%d", tmpPrefix, os.Getpid(), n)
				l.write(name, "somebody's")
				taken = append(taken, name)
				if at != "" {
					break // the other file moves, so that there is a record
				}
			}
			if at == "" {
				s := l.move(nil)
				if len(s.Failed) != 2 || !strings.Contains(s.Failed[0].Reason, filepath.Base(taken[0])) {
					t.Errorf("%+v", s)
				}
				l.has(fast+"a", "first")
				l.has(fast+"b", "second")
			} else {
				l.cut(at)
				l.move(nil)
			}
			for _, name := range taken {
				l.has(name, "somebody's")
			}
		})
	}
}
