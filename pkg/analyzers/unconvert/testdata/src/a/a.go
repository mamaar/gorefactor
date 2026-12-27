package a

import "unsafe"

type number int

type alias = int

const typed number = 1

func use(...any) {}

func generic[T ~int](v T) {
	use(T(v)) // want `unnecessary conversion`
	use(int(v))
}

func rounded[T ~float64](x, y T) {
	use(T(x * y))
}

func conversions(i int, n number, a alias, s string, b []byte, fn func(), p *int, sh uint) {
	use(int(i))       // want `unnecessary conversion`
	use(number(n))    // want `unnecessary conversion`
	use(int(a))       // want `unnecessary conversion`
	use(alias(i))     // want `unnecessary conversion`
	use(int(i * i))   // want `unnecessary conversion`
	use(number(typed)) // want `unnecessary conversion`
	use(string(s))    // want `unnecessary conversion`
	use([]byte(b))    // want `unnecessary conversion`
	use((func())(fn)) // want `unnecessary conversion`
	use(any(any(i)))  // want `unnecessary conversion`
	use(int(len(s)))  // want `unnecessary conversion`
	use(byte(s[0]))   // want `unnecessary conversion`

	use(number(i), int(n))
	use(int(1), number(1<<3), rune('a'), string("x"))
	use(int(1<<sh), int(-(1 << sh)), bool(i == 1), bool(!(i < 1)), bool(true))
	use(uintptr(unsafe.Pointer(p)))
}

// An explicit conversion rounds, where the compiler may else fuse operations.
func floats(x, y float64, k float32, c complex128) {
	use(float64(x), float64(x*y), float32(k*k), complex128(c*c))
}
