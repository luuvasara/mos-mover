package mover

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// CommandResult is what the command after a run did.
type CommandResult struct {
	Command string  `json:"command"`
	Running bool    `json:"running,omitempty"`
	Code    int     `json:"code"`            // -1: it did not end by itself
	Error   string  `json:"error,omitempty"` // why it did not succeed
	Output  string  `json:"output,omitempty"`
	Seconds float64 `json:"seconds"`
}

// due says whether the command runs after a run with this result. A stopped
// run never starts it: somebody, or a shutdown, asked for an end. recovered
// says that this run finished a move an interrupted one began, which counts as
// moved.
func (a AfterRun) due(s *Summary, recovered bool) bool {
	return a.Enabled && !s.Stopped && (a.Empty || s.Moved > 0 || recovered) && (a.Problems || len(s.Failed) == 0)
}

// after runs the command, still under the run's lock: no other run starts while
// it runs. What it leaves running, ex. MOS's SnapRAID sync, is not waited for.
func (r *run) after(ctx context.Context) {
	a, s := r.o.Settings.After, &r.status.Summary
	if !a.due(s, r.o.recovered) {
		return
	}
	if r.o.NoCommand != nil {
		s.After = &CommandResult{Command: a.Command, Code: -1, Error: r.o.NoCommand.Error()}
		return
	}
	s.After = &CommandResult{Command: a.Command, Running: true}
	r.rt.write(r.status)
	s.After = runCommand(ctx, a.Command, time.Duration(a.Minutes)*time.Minute)
}

// outputKept is how much of the end of the command's output is kept.
const outputKept = 2000

type tail []byte

func (t *tail) Write(p []byte) (int, error) {
	*t = append(*t, p...)
	if n := len(*t) - outputKept; n > 0 {
		*t = (*t)[n:]
	}
	return len(p), nil
}

// killWait is how long a command has to end after it was asked to.
var killWait = 10 * time.Second

// runCommand starts the program itself, with no shell and no file names.
func runCommand(ctx context.Context, line string, limit time.Duration) *CommandResult {
	res := &CommandResult{Command: line, Code: -1}
	argv := strings.Fields(line)
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	var out tail
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = "/"
	cmd.Env = append(os.Environ(), "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin")
	cmd.Stdout, cmd.Stderr = &out, &out
	// A group of its own, so that what it started ends with it.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = killWait
	start := time.Now()
	err := cmd.Run()
	res.Seconds = time.Since(start).Seconds()
	res.Output = strings.ToValidUTF8(string(out), "")
	if cmd.ProcessState != nil {
		res.Code = cmd.ProcessState.ExitCode()
	}
	switch {
	case ctx.Err() != nil && cmd.Process != nil:
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) // what did not listen
		res.Code = -1
		if errors.Is(context.Cause(ctx), context.DeadlineExceeded) {
			res.Error = fmt.Sprintf("ended at the time limit of %v", limit)
		} else {
			res.Error = stopReason(ctx)
		}
	case errors.Is(err, exec.ErrWaitDelay):
		// It ended well and left something behind that still holds its output.
	case err != nil:
		res.Error = err.Error()
	}
	return res
}
