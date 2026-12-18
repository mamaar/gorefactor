package a

func plain() {} // want `finding`

func trailing() {} //nolint:probe // reason

func bare() {} //nolint

func everything() {} //nolint:all

func plugin() {} //nolint:gorefactor

func listed() {} //nolint:other, Probe

func other() {} //nolint:other // want `finding`

func mention() {} //nolintlint is not a directive // want `finding`

// documented is covered with everything inside it.
//
//nolint:probe // reason
func documented() {
	_ = func() {}

	println()
}

func after() {} // want `finding`

func inside() { // want `finding`
	//nolint:probe
	_ = func() {
		_ = func() {}
	}

	_ = func() {} // want `finding`
}
