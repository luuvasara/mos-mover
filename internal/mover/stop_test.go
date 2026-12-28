package mover

import (
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// utmpWith is a utmp file: a boot record, then the run level.
func utmpWith(t *testing.T, level byte) string {
	size := 384
	if runtime.GOARCH == "arm64" {
		size = 400
	}
	b := make([]byte, 2*size)
	binary.NativeEndian.PutUint16(b, 2)
	binary.NativeEndian.PutUint16(b[size:], 1)
	binary.NativeEndian.PutUint32(b[size+4:], uint32('2')<<8|uint32(level))
	file := filepath.Join(t.TempDir(), "utmp")
	if err := os.WriteFile(file, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestGoingDown(t *testing.T) {
	for level, want := range map[byte]bool{'0': true, '6': true, '2': false, '1': false} {
		if got := goingDown(utmpWith(t, level)); got != want {
			t.Errorf("level %c: %v", level, got)
		}
	}
	if goingDown(filepath.Join(t.TempDir(), "none")) {
		t.Error("no utmp is not a shutdown")
	}
}

func quick(t *testing.T) {
	old := watchEvery
	watchEvery = 5 * time.Millisecond
	t.Cleanup(func() { watchEvery = old })
}

func ended(ctx context.Context) bool {
	select {
	case <-ctx.Done():
		return true
	case <-time.After(300 * time.Millisecond):
		return false
	}
}

func TestWatchShutdown(t *testing.T) {
	quick(t)
	for level, want := range map[byte]bool{'0': true, '6': true, '2': false} {
		ctx, end := Runtime(t.TempDir()).watch(context.Background(), utmpWith(t, level))
		if got := ended(ctx); got != want {
			t.Errorf("level %c: ended %v", level, got)
		} else if want && stopReason(ctx) != errShutdown.Error() {
			t.Error(stopReason(ctx))
		}
		end()
	}
}

func TestStopButton(t *testing.T) {
	quick(t)
	l := newLab(t)
	l.write(fast+"f", "x")
	if running, err := l.rt.Stop(); running || err != nil {
		t.Fatal(running, err)
	}
	// A request left from an earlier run does not stop this one.
	l.must(os.MkdirAll(string(l.rt), 0o755))
	l.must(os.WriteFile(l.rt.stopFile(), nil, 0o644))
	asked := false
	s, err := move(context.Background(), l.o, l.rt, func(step string) error {
		if step == "created" && !asked {
			asked = true
			if running, err := l.rt.Stop(); !running || err != nil {
				t.Error(running, err)
			}
			time.Sleep(200 * time.Millisecond)
		}
		return nil
	})
	l.must(err)
	if !asked || !s.Stopped || s.StopReason != errStopAsked.Error() || s.Moved != 0 {
		t.Fatalf("%v %+v", asked, s)
	}
	l.has(fast+"f", "x")
	l.gone(disk1 + "f")
	l.noLeftovers()
	if s := l.move(nil); s.Moved != 1 || s.Stopped {
		t.Fatalf("the next run goes on: %+v", s)
	}
}
