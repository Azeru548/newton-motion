//go:build windows

package agents

import "os/exec"

// configureProcess leaves Windows process handling to os/exec. There is no
// portable process-group kill; callers still get the timeout and the captured
// output, but grandchildren may outlive a killed parent.
func configureProcess(cmd *exec.Cmd) {}
