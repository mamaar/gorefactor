package group

func plain() {} // want `finding \(family probe\)`

func byGroup() {} //nolint:family // reason

func byName() {} //nolint:probe

func other() {} //nolint:other // want `finding`
