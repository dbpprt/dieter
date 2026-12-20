package connectors

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// Bounds of one CLI call.
const (
	DefaultTimeout  = 50 * time.Second
	MaxTimeout      = 120 * time.Second
	maxArgs         = 128
	maxArgBytes     = 32 << 10
	maxStdinBytes   = 1 << 20
	maxOutputBytes  = 100_000
	killGracePeriod = 2 * time.Second
)

// Call is one dieter CLI invocation.
type Call struct {
	Args    []string
	Stdin   string
	Timeout time.Duration
}

// Result is what a call printed and how it ended.
type Result struct {
	Stdout, Stderr string
	// Truncated reports output beyond maxOutputBytes that was dropped.
	Truncated bool
	ExitCode  int
	TimedOut  bool
	Duration  time.Duration
	// OutputBytes counts everything the command wrote.
	OutputBytes int64
}

// Validate checks a call before it runs.
func (c Call) Validate() error {
	if len(c.Args) > maxArgs {
		return fmt.Errorf("at most %d arguments are allowed", maxArgs)
	}
	for _, arg := range c.Args {
		if len(arg) > maxArgBytes || strings.ContainsRune(arg, 0) {
			return errors.New("an argument is too long or contains a NUL byte")
		}
	}
	if len(c.Stdin) > maxStdinBytes {
		return fmt.Errorf("stdin is limited to %d bytes", maxStdinBytes)
	}
	if c.Timeout < 0 || c.Timeout > MaxTimeout {
		return fmt.Errorf("timeout must be at most %d seconds", int(MaxTimeout.Seconds()))
	}
	return nil
}

// Executor runs the daemon's own dieter binary.
type Executor struct {
	// Binary is the dieter executable, normally the daemon's own.
	Binary string
	// Root is the daemon's DIETER_HOME, which the CLI talks to.
	Root string
	// Dir is the working directory, normally the operator's home.
	Dir string
	// Environment is the daemon's environment; turn tokens and gateway
	// overrides are removed before a call.
	Environment []string
}

// Run executes call and returns its output. A call that outlives its
// timeout, or whose caller went away, is killed with its process group and
// returns what it printed so far.
func (e Executor) Run(ctx context.Context, call Call) Result {
	timeout := call.Timeout
	if timeout == 0 {
		timeout = DefaultTimeout
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	command := exec.CommandContext(runCtx, e.Binary, call.Args...)
	command.Dir = e.Dir
	command.Env = e.environment()
	command.Stdin = strings.NewReader(call.Stdin)
	output := &cappedOutput{limit: maxOutputBytes}
	command.Stdout, command.Stderr = output.stream(false), output.stream(true)
	prepareProcessGroup(command)
	command.WaitDelay = killGracePeriod
	started := time.Now()
	err := command.Run()
	// Whatever the command left running in its group ends with the call.
	endProcessGroup(command)
	result := Result{Duration: time.Since(started)}
	result.Stdout, result.Stderr, result.Truncated, result.OutputBytes = output.result()
	var exitErr *exec.ExitError
	switch {
	case runCtx.Err() != nil && ctx.Err() == nil:
		result.TimedOut, result.ExitCode = true, -1
	case errors.As(err, &exitErr):
		result.ExitCode = exitErr.ExitCode()
	case errors.Is(err, exec.ErrWaitDelay) && command.ProcessState != nil:
		// The command exited, but a process it started kept its output open.
		result.ExitCode = command.ProcessState.ExitCode()
	case err != nil:
		result.ExitCode = -1
		if result.Stderr != "" {
			result.Stderr += "\n"
		}
		result.Stderr += err.Error()
	}
	return result
}

func (e Executor) environment() []string {
	values := make([]string, 0, len(e.Environment)+3)
	for _, entry := range e.Environment {
		key, _, _ := strings.Cut(entry, "=")
		switch key {
		// A connector call runs as the operator, never as an agent turn, and
		// always against this machine's daemon.
		case "DIETER_TURN_TOKEN", "DIETER_CARD_ID", "DIETER_GATEWAY", "DIETER_HOME", "TERM", "NO_COLOR":
			continue
		}
		values = append(values, entry)
	}
	return append(values, "DIETER_HOME="+e.Root, "TERM=dumb", "NO_COLOR=1")
}

// cappedOutput keeps the first bytes of stdout and stderr together, up to a
// shared limit, and counts the rest.
type cappedOutput struct {
	mu        sync.Mutex
	limit     int
	stdout    bytes.Buffer
	stderr    bytes.Buffer
	total     int64
	truncated bool
}

type outputStream struct {
	output *cappedOutput
	stderr bool
}

func (o *cappedOutput) stream(stderr bool) *outputStream {
	return &outputStream{output: o, stderr: stderr}
}

func (s *outputStream) Write(p []byte) (int, error) {
	o := s.output
	o.mu.Lock()
	defer o.mu.Unlock()
	o.total += int64(len(p))
	room := o.limit - o.stdout.Len() - o.stderr.Len()
	keep := p
	if len(keep) > room {
		keep, o.truncated = keep[:max(room, 0)], true
	}
	if s.stderr {
		o.stderr.Write(keep)
	} else {
		o.stdout.Write(keep)
	}
	return len(p), nil
}

func (o *cappedOutput) result() (string, string, bool, int64) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return strings.ToValidUTF8(o.stdout.String(), "�"), strings.ToValidUTF8(o.stderr.String(), "�"), o.truncated, o.total
}
