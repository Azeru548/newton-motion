//go:build !windows

package agents

import (
	"errors"
	"os/exec"
	"syscall"
)

// configureProcess puts the child in its own process group so cancellation
// kills helpers it spawned, not only the top-level executable. It is a process
// boundary, not a filesystem sandbox.
func configureProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}
		return err
	}
}
