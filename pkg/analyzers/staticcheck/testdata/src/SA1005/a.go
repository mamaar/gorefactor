package a

import (
	"context"
	"os/exec"
)

func f(ctx context.Context, s string) {
	exec.Command("ls -l") // want `first argument to exec.Command`
	exec.Command("ls / /tmp", "-l")
	exec.CommandContext(ctx, "echo a b") // want `first argument to exec.Command`
	exec.Command("/Program Files/x/y")
	exec.Command(`C:\Program Files\x.exe`)
	exec.Command("ls", "-l /tmp")
	exec.Command(s)
}
