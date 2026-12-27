package a

import (
	"os"
	"os/signal"
	"syscall"
)

func f(c chan os.Signal) {
	signal.Notify(c, os.Kill)                       // want `cannot be trapped`
	signal.Notify(c, os.Interrupt, syscall.SIGKILL) // want `cannot be trapped`
	signal.Ignore(syscall.SIGSTOP)                  // want `cannot be trapped`
	signal.Reset(os.Kill)                           // want `cannot be trapped`
	signal.Notify(c, os.Interrupt, syscall.SIGTERM)
}
