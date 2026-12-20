//go:build unix

package connectors

import (
	"os/exec"
	"syscall"
)

// prepareProcessGroup runs the command in its own process group, so a
// timeout also ends what it started (a terminal attach, an editor).
func prepareProcessGroup(command *exec.Cmd) {
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	command.Cancel = func() error {
		if command.Process == nil {
			return nil
		}
		return syscall.Kill(-command.Process.Pid, syscall.SIGKILL)
	}
}

// endProcessGroup kills what is left of the command's process group after
// it exited, such as a background child that kept its output open.
func endProcessGroup(command *exec.Cmd) {
	if command.Process != nil {
		_ = syscall.Kill(-command.Process.Pid, syscall.SIGKILL)
	}
}
