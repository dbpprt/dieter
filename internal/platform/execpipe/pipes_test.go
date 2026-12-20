package execpipe

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"runtime/debug"
	"testing"

	"golang.org/x/sys/unix"
)

// Lowering RLIMIT_NOFILE and disabling GC must not affect other tests.
func TestPartialPipeFailure(t *testing.T) {
	if os.Args[len(os.Args)-1] != "pipe-limit-child" {
		c := exec.Command(os.Args[0], "-test.run=^TestPartialPipeFailure$", "--", "pipe-limit-child")
		if b, err := c.CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, b)
		}
		return
	}
	debug.SetGCPercent(-1)
	var limit unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_NOFILE, &limit); err != nil {
		t.Fatal(err)
	}
	limit.Cur = 96
	if err := unix.Setrlimit(unix.RLIMIT_NOFILE, &limit); err != nil {
		t.Fatal(err)
	}
	// Initialize the runtime poller before measuring available pipe slots.
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	_ = r.Close()
	_ = w.Close()
	var files []*os.File
	for {
		f, err := os.Open(os.DevNull)
		if errors.Is(err, unix.EMFILE) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}
	freePair := func() {
		for range 2 {
			i := len(files) - 1
			if i < 0 {
				t.Fatal("insufficient test headroom")
			}
			if err := files[i].Close(); err != nil {
				t.Fatal(err)
			}
			files = files[:i]
		}
	}
	for pairs, stage := range []string{"stdin", "stdout", "stderr"} {
		if stage != "stdin" {
			freePair()
		}
		for range 5 {
			cmd := exec.Command("/bin/cat")
			if _, _, _, err := OpenAll(cmd); !errors.Is(err, unix.EMFILE) {
				t.Fatalf("%s allocation: %v", stage, err)
			}
			// Recover every available pair immediately without relying on finalizers.
			var ends []io.Closer
			if (cmd.Stdin != nil) != (pairs >= 1) || (cmd.Stdout != nil) != (pairs == 2) {
				t.Fatalf("missed intended failure at %s", stage)
			}
			for range pairs {
				r, w, err := os.Pipe()
				if err != nil {
					t.Fatalf("stranded %s pipe ends: %v", stage, err)
				}
				ends = append(ends, r, w)
			}
			for _, f := range ends {
				_ = f.Close()
			}
		}
	}
	for _, f := range files {
		_ = f.Close()
	}
	cmd := exec.Command("/bin/cat")
	in, out, err := Open(cmd)
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_ = in.Close()
	_, readErr := io.ReadAll(out)
	if err := cmd.Wait(); err != nil || readErr != nil {
		t.Fatalf("recovery: %v, %v", readErr, err)
	}
}
