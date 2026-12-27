package a

import "time"

const short = 5

const typed time.Duration = 5

func f(n time.Duration) {
	time.Sleep(1)  // want `sleeping for 1 nanoseconds`
	time.Sleep(42) // want `sleeping for 42 nanoseconds`
	time.Sleep(0)
	time.Sleep(short)
	time.Sleep(typed)
	time.Sleep(201)
	time.Sleep(2 * time.Second)
	time.Sleep(n)
}
