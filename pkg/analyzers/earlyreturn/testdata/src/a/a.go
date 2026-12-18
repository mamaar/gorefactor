package a

func f(ok bool) {
	if ok { // want `Invert condition into an early return`
		work()
		work()
		work()
		work()
		work()
	}
}

func guarded(ok bool) {
	if !ok {
		return
	}
	work()
}

func work() {}
