package a

func f(s []int, str string) {
	_ = cap(s) < 0     // want `builtin function cap does not return negative values`
	_ = 0 > cap(s)     // want `builtin function cap does not return negative values`
	_ = cap(s) <= -1   // want `builtin function cap does not return negative values`
	_ = len(s) < -1    // want `builtin function len does not return negative values`
	_ = len(str) == -1 // want `builtin function len does not return negative values`
	_ = len(s) < 0     // gocritic's sloppyLen
	_ = cap(s) == 0
	_ = cap(s) > 0
}
