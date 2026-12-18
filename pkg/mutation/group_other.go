//go:build !unix

package mutation

import "os/exec"

// runGroup runs cmd. Processes it leaves behind stay.
func runGroup(cmd *exec.Cmd) { _ = cmd.Run() }
