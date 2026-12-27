package a

func f(c chan func(), s []int) {
	for x := range c {
		defer x() // want `defers in this range loop won't run unless the channel gets closed`
	}

	for range c {
		func() {
			defer println()
		}()
	}

	for range s {
		defer println()
	}
}
