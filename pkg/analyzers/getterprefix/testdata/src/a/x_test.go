package a_test

type outer struct{}

func (outer) GetOuter() int { return 0 } // want `method outer.GetOuter has a Get prefix: rename it to Outer$`
