package a

import "fmt"

type App struct{}

func (a *App) PDF() error {
	err := work()
	if err != nil {
		return err // want `"app PDF: %w"`
	}
	return nil
}

func New() error {
	err := work()
	if err != nil {
		return err // want `"a new: %w"`
	}
	return nil
}

func parseOLSurface() error {
	err := work()
	if err != nil {
		return err // want `"parse OL surface: %w"`
	}
	return nil
}

func walk(n int) error {
	var err error
	if n > 1 {
		err = walk(n - 1)
		if err != nil {
			return err
		}
	}
	if err := walk(n - 2); err != nil {
		return err
	}
	err = work()
	if err != nil {
		return err // want `"a walk: %w"`
	}
	return nil
}

func walkAll[T any](v T) error {
	err := walkAll[T](v)
	if err != nil {
		return err
	}
	return nil
}

func inTransaction(fn func() error) error { return fn() }

func importAll() error {
	err := inTransaction(func() error {
		err := work()
		if err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return err // want `"import all: %w"`
	}
	return nil
}

func newHandler() (func() error, error) {
	return func() error {
		err := work()
		if err != nil {
			return err // want `"new handler: %w"`
		}
		return nil
	}, nil
}

func startServer() error {
	err := openStore()
	if err != nil {
		return fmt.Errorf("serve: Open Store: %w", err)
	}
	return nil
}

func openStore() error {
	err := work()
	if err != nil {
		return err // want `"open store: %w"`
	}
	return nil
}

var handler = func() error {
	err := work()
	if err != nil {
		return err
	}
	return nil
}
