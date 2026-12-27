package a

import "time"

func f(t, u *time.Timer, d time.Duration) {
	if !t.Reset(d) { // want `it is not possible to use Reset's return value correctly`
		<-t.C
	}

	if t.Reset(d) == false { // want `it is not possible to use Reset's return value correctly`
		select {
		case <-t.C:
		default:
		}
	}

	if !t.Stop() {
		<-t.C
	}

	if !t.Reset(d) {
		<-u.C
	}

	if t.Reset(d) {
		println()
	}

	t.Reset(d)
}
