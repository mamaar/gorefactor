package a

func f(c chan int) {
	for {
		select {
		case <-c:
		default: // want `should not have an empty default case`
		}
	}
}

func g(c chan int) {
	for {
		select {
		case <-c:
		default:
			println()
		}
	}
}

func h(c chan int, n int) {
	for n > 0 {
		select {
		case <-c:
		default:
		}
	}

	for {
		println()
		select {
		case <-c:
		default:
		}
	}
}
