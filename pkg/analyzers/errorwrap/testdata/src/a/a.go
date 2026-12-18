package a

import "fmt"

func bare() error {
	err := work()
	if err != nil {
		return err // want `bare error return without wrapping`
	}
	return nil
}

func wrapped() error {
	err := work()
	if err != nil {
		return fmt.Errorf("work: %w", err)
	}
	return nil
}

func work() error { return nil }
