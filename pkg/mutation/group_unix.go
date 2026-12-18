//go:build unix

package mutation

import (
	"os/exec"
	"syscall"
)

// runGroup runs cmd and ends the processes it leaves behind.
func runGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	_ = cmd.Run()

	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}
