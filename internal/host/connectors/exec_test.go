//go:build unix

package connectors

import (
	"context"
	"strings"
	"testing"
	"time"
)

func shell(script string, environment ...string) (Executor, Call) {
	return Executor{Binary: "/bin/sh", Root: "/tmp/dieter-home", Dir: "/", Environment: environment}, Call{Args: []string{"-c", script}}
}

func TestExecutorReportsOutputAndExitStatus(t *testing.T) {
	t.Parallel()
	executor, call := shell(`echo out; echo err >&2; exit 3`)
	result := executor.Run(t.Context(), call)
	if result.Stdout != "out\n" || result.Stderr != "err\n" || result.ExitCode != 3 || result.TimedOut {
		t.Fatalf("result: %+v", result)
	}
}

func TestExecutorStopsAtTimeoutWithPartialOutput(t *testing.T) {
	t.Parallel()
	// The background sleep keeps the output pipe open: only killing the
	// whole process group ends the call on time.
	executor, call := shell(`echo started; sleep 30 & sleep 30`)
	call.Timeout = 500 * time.Millisecond
	started := time.Now()
	result := executor.Run(t.Context(), call)
	if !result.TimedOut || result.Stdout != "started\n" {
		t.Fatalf("result: %+v", result)
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("the call took %s", elapsed)
	}
}

func TestExecutorReportsSuccessWhenAChildKeepsOutputOpen(t *testing.T) {
	t.Parallel()
	// The command exits 0 but leaves a child holding stdout: the call
	// returns after the wait delay with the command's own status, and the
	// child is ended with it.
	executor, call := shell(`echo done; sleep 30 &`)
	started := time.Now()
	result := executor.Run(t.Context(), call)
	if result.ExitCode != 0 || result.TimedOut || result.Stdout != "done\n" || result.Stderr != "" {
		t.Fatalf("result: %+v", result)
	}
	if elapsed := time.Since(started); elapsed > killGracePeriod+3*time.Second {
		t.Fatalf("the call took %s", elapsed)
	}
}

func TestExecutorStopsWhenTheCallerLeaves(t *testing.T) {
	t.Parallel()
	executor, call := shell(`sleep 30`)
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	result := executor.Run(ctx, call)
	if result.TimedOut || result.ExitCode == 0 {
		t.Fatalf("result: %+v", result)
	}
}

func TestExecutorRunsAsTheOperatorAgainstThisDaemon(t *testing.T) {
	t.Parallel()
	executor, call := shell(`echo "$DIETER_HOME|$DIETER_TURN_TOKEN|$DIETER_CARD_ID|$DIETER_GATEWAY|$KEEP|$NO_COLOR"`,
		"DIETER_TURN_TOKEN=secret", "DIETER_CARD_ID=c_1", "DIETER_GATEWAY=https://other", "DIETER_HOME=/elsewhere", "KEEP=yes", "PATH=/usr/bin:/bin")
	result := executor.Run(t.Context(), call)
	if strings.TrimSpace(result.Stdout) != "/tmp/dieter-home||||yes|1" {
		t.Fatalf("environment: %q", result.Stdout)
	}
}

func TestExecutorCapsOutput(t *testing.T) {
	t.Parallel()
	executor, call := shell(`head -c 300000 /dev/zero | tr '\0' a`)
	result := executor.Run(t.Context(), call)
	if !result.Truncated || len(result.Stdout) != maxOutputBytes || result.OutputBytes != 300000 {
		t.Fatalf("truncated=%v stdout=%d total=%d", result.Truncated, len(result.Stdout), result.OutputBytes)
	}
}

func TestCallValidation(t *testing.T) {
	t.Parallel()
	for name, call := range map[string]Call{
		"too many args": {Args: make([]string, maxArgs+1)},
		"NUL":           {Args: []string{"a\x00b"}},
		"long stdin":    {Stdin: strings.Repeat("x", maxStdinBytes+1)},
		"long timeout":  {Timeout: MaxTimeout + time.Second},
	} {
		if call.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
