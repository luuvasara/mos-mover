package mover

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// lie makes the file system report everything of the file "wrong" after its
// first 4096 bytes as a hole.
func lie(t *testing.T) {
	old := seek
	t.Cleanup(func() { seek = old })
	seek = func(f *os.File, off int64, whence int) (int64, error) {
		if filepath.Base(f.Name()) != "wrong" || whence != seekData && whence != seekHole {
			return old(f, off, whence)
		}
		if whence == seekData && off >= 4096 {
			return 0, syscall.ENXIO
		}
		if whence == seekHole {
			return 4096, nil
		}
		return off, nil
	}
}

func TestWrongHoleKeepsSource(t *testing.T) {
	l := newLab(t)
	content := strings.Repeat("x", 1<<20)
	l.write(fast+"wrong", content)
	lie(t)
	s := l.move(nil)
	if s.Moved != 0 || len(s.Failed) != 1 {
		t.Errorf("%+v", s)
	}
	l.has(fast+"wrong", content)
	l.gone(disk1 + "wrong")
	l.gone(disk2 + "wrong")
	l.noLeftovers()
}

// Two moves with the same name must not put it on two disks of the target, as
// the pool would show only one of the two.
func TestSameNameFromTwoMoves(t *testing.T) {
	l := newLab(t)
	l.write("pools.json", `[{"name":"fast","type":"xfs","data_devices":[{"slot":1}]},
 {"name":"other","type":"xfs","data_devices":[{"slot":1}]},
 {"name":"slow","type":"mergerfs","data_devices":[{"slot":1},{"slot":"2"}],"config":{"policies":{"create":"mfs"}}}]`)
	l.mkdir("mnt/other")
	l.host.mounts[l.p("mnt/other")] = "xfs"
	l.host.free[l.p("mergerfs/slow/disk1")] = 1<<30 + 1
	l.host.free[l.p("mergerfs/slow/disk2")] = 1 << 30
	l.o.Settings.Moves = append(l.o.Settings.Moves, Move{From: "other", To: "slow", Folder: "media"})
	l.write(fast+"x", "first")
	l.write("mnt/other/media/x", "second")
	s := l.move(nil)
	if s.Moved != 1 || len(s.Conflicts) != 1 {
		t.Errorf("%+v", s)
	}
	l.has(disk1+"x", "first")
	l.gone(disk2 + "x")
	l.has("mnt/other/media/x", "second")
	l.noLeftovers()
}
