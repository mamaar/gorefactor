package a

func f() error {
	if err := work(); err != nil { // want `if-init assignment should be split`
		return err
	}
	return nil
}

func g() error {
	err := work()
	if err != nil {
		return err
	}
	return nil
}

func work() error { return nil }
