package a

const minus = -1

var Package int = 1

type S struct{ a int }

func f(h string, g float64, p *S) {
	var a int = 0x10         // want `should omit type int from declaration`
	var b bool = true        // want `omit type bool`
	var c rune = 'a'         // want `omit type rune`
	var d int = int(3)       // want `omit type int`
	var e float64 = g + 1    // want `omit type float64`
	var i *S = &S{}          // want `omit type \*S`
	var j, k int = 1, len(h) // want `omit type int`
	var l string = h[0:1]    // want `omit type string`
	var m int = -1
	var n int = minus
	var o string = "a" + "b"
	var q int = 1 << len(h)
	var r bool = p == nil
	var s bool = !true
	var t int = (1)
	var u, v int = len(h), -1
	var _ int = 1
	_, _, _, _, _, _, _, _, _, _, _ = a, b, c, d, e, i, j, k, l, m, n
	_, _, _, _, _, _, _ = o, q, r, s, t, u, v
}
