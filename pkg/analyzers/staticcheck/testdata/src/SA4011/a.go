package a

func f(c chan int, v any, n int) {
	for {
		switch n {
		case 1:
			println()
			break // want `ineffective break statement`
		case 2:
			if n > 0 {
				break // want `ineffective break statement`
			}
		case 3:
			if n > 0 {
				break
			}
			println()
		case 4:
			break
		}
	}

	for range c {
		select {
		case <-c:
			println()
			break // want `ineffective break statement`
		}

		switch v.(type) {
		case int:
			if n > 0 {
				println()
			} else {
				break // want `ineffective break statement`
			}
		}
	}

	switch n {
	case 1:
		println()
		break
	}

	for {
		func() {
			switch n {
			case 1:
				println()
				break
			}
		}()
	}
}
