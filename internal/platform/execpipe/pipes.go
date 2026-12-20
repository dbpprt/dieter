// Package execpipe prepares the standard pipes of a subprocess as one unit.
package execpipe

import (
	"io"
	"os/exec"
)

// Open sets up stdin and stdout. On success the caller must call Start, which
// takes ownership of all child ends even if it fails. Before Start, os/exec
// cannot clean up a partially configured command, so release both ends here.
func Open(cmd *exec.Cmd) (io.WriteCloser, io.ReadCloser, error) {
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		closePair(in, cmd.Stdin)
		return nil, nil, err
	}
	return in, out, nil
}

// OpenAll also pipes stderr, preserving the two output streams.
func OpenAll(cmd *exec.Cmd) (io.WriteCloser, io.ReadCloser, io.ReadCloser, error) {
	in, out, err := Open(cmd)
	if err != nil {
		return nil, nil, nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		closePair(in, cmd.Stdin)
		closePair(out, cmd.Stdout)
		return nil, nil, nil, err
	}
	return in, out, stderr, nil
}

// Only invoked for pipes we successfully opened, never caller-owned streams.
func closePair(parent io.Closer, child any) {
	_ = parent.Close()
	if c, ok := child.(io.Closer); ok {
		_ = c.Close()
	}
}
