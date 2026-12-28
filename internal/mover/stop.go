package mover

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

// Why a run ended early, as the report says it.
var (
	errStopAsked = errors.New("stopped on request")
	errShutdown  = errors.New("stopped because the server is shutting down or restarting")
)

const utmpFile = "/run/utmp"

// watchEvery is how soon a run notices a stop or a shutdown.
var watchEvery = time.Second

func (r Runtime) stopFile() string { return filepath.Join(string(r), "stop") }

// Stop asks the run that is going on to end. It says false if there is none.
// A file and not a signal: the process number in the status may by then belong
// to another program.
func (r Runtime) Stop() (bool, error) {
	if release, err := r.Lock(); err == nil {
		release()
		return false, nil
	}
	return true, os.WriteFile(r.stopFile(), nil, 0o644)
}

// watch ends the context when a stop is asked for, or when the server goes
// down: MOS tells plugins nothing then, and a disk with an open copy on it
// cannot be unmounted. Call it with the lock held.
func (r Runtime) watch(ctx context.Context, utmp string) (context.Context, func()) {
	_ = os.Remove(r.stopFile()) // meant for an earlier run
	ctx, cancel := context.WithCancelCause(ctx)
	t := time.NewTicker(watchEvery)
	go func() {
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			if _, err := os.Stat(r.stopFile()); err == nil {
				cancel(errStopAsked)
			} else if goingDown(utmp) {
				cancel(errShutdown)
			}
		}
	}()
	return ctx, func() { cancel(nil) }
}

func stopReason(ctx context.Context) string {
	if err := context.Cause(ctx); errors.Is(err, errStopAsked) || errors.Is(err, errShutdown) {
		return err.Error()
	}
	return "stopped by a signal"
}

// goingDown reads the run level that init records in utmp: 0 is a shutdown and
// 6 a restart.
func goingDown(utmp string) bool {
	b, err := os.ReadFile(utmp)
	if err != nil {
		return false
	}
	size := 384 // struct utmp; its times are wider on arm64
	if runtime.GOARCH == "arm64" {
		size = 400
	}
	const runLevel = 1 // ut_type RUN_LVL; the low byte of ut_pid is the level
	for ; len(b) >= size; b = b[size:] {
		if binary.NativeEndian.Uint16(b) == runLevel {
			level := byte(binary.NativeEndian.Uint32(b[4:]))
			return level == '0' || level == '6'
		}
	}
	return false
}
