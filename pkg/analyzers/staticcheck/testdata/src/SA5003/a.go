package a

import (
	"os"
	"runtime"
)

func f(c chan int, m interface{ Lock() }) {
	for {
		defer println() // want `defers in this infinite loop will never run`
		<-c
	}
}

func g(c chan int) {
	for {
		defer println()
		if <-c == 0 {
			return
		}
	}
}

func h(c chan int) {
	for {
		defer println()
		if <-c == 0 {
			break
		}
	}
}

func i(c chan int) {
	for range c {
		defer println()
	}
}

func j() {
	for {
		func() {
			defer println()
		}()
	}
}

func k(c chan int) {
	for {
		defer println()
		if <-c == 0 {
			runtime.Goexit()
		}
		if <-c == 1 {
			panic("")
		}
		os.Getpid()
	}
}
