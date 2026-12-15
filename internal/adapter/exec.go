// SPDX-License-Identifier: AGPL-3.0-or-later

package adapter

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

// Cmd is a fully resolved process invocation. Argv is passed to execve
// directly: no shell is ever involved, so filenames cannot be interpreted.
type Cmd struct {
	Argv       []string
	Env        []string
	ExtraFiles []*os.File // inherited as fd 3, 4, ...
	Dir        string     // working directory; empty means the caller's
}

// Process is a started command.
type Process interface {
	// Stdout is the command's standard output; it must be drained before Wait.
	Stdout() io.Reader
	// Wait blocks until exit and returns the exit code (-1 if not run to
	// completion) and the captured, bounded stderr.
	Wait() (exit int, stderr []byte, err error)
}

// Executor starts commands. It exists so the adapter can be tested without borg.
type Executor interface {
	Start(ctx context.Context, c Cmd) (Process, error)
}

const (
	maxStderr = 64 << 10
	// termGrace is how long borg gets to release its lock after SIGTERM.
	termGrace = 10 * time.Second
)

// OSExecutor runs real processes.
type OSExecutor struct{}

type osProcess struct {
	cmd    *exec.Cmd
	stdout io.ReadCloser
	stderr *boundedBuffer
}

// Start implements Executor.
func (OSExecutor) Start(ctx context.Context, c Cmd) (Process, error) {
	cmd := exec.CommandContext(ctx, c.Argv[0], c.Argv[1:]...) // #nosec G204 -- argv only, never a shell
	cmd.Env = c.Env
	cmd.ExtraFiles = c.ExtraFiles
	cmd.Dir = c.Dir
	// SIGTERM lets borg release the repository lock; SIGKILL after the grace period.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = termGrace
	// Stdin is /dev/null (nil): borg must never prompt.
	buf := &boundedBuffer{max: maxStderr}
	cmd.Stderr = buf
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &osProcess{cmd: cmd, stdout: out, stderr: buf}, nil
}

func (p *osProcess) Stdout() io.Reader { return p.stdout }

func (p *osProcess) Wait() (int, []byte, error) {
	err := p.cmd.Wait()
	var ee *exec.ExitError
	switch {
	case err == nil:
		return 0, p.stderr.Bytes(), nil
	case errors.As(err, &ee):
		return ee.ExitCode(), p.stderr.Bytes(), nil
	default:
		return -1, p.stderr.Bytes(), err
	}
}

// boundedBuffer keeps the first max bytes written and discards the rest.
type boundedBuffer struct {
	mu  sync.Mutex
	max int
	b   []byte
}

func (w *boundedBuffer) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if room := w.max - len(w.b); room > 0 {
		if len(p) < room {
			room = len(p)
		}
		w.b = append(w.b, p[:room]...)
	}
	return len(p), nil
}

func (w *boundedBuffer) Bytes() []byte {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]byte(nil), w.b...)
}
