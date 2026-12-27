package a

const (
	first = iota
	second
)

const none = 0

const (
	shifted = 1 << iota
	more
)

func f(x, y int) {
	_ = x ^ 0     // want `x \^ 0 always equals x`
	_ = x | 0     // want `x \| 0 always equals x`
	_ = x & 0     // want `x & 0 always equals 0`
	_ = x | first // want `always equals x`
	_ = x & first // want `always equals 0`
	_ = x ^ none
	x |= 0
	_ = x | second
	_ = x | shifted
	_ = x + 0
	_ = x &^ 0
	_ = x << 0
	_ = 0 | 1
}
