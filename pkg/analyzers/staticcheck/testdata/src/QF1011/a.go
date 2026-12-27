package a

import (
	"io"
	"os"
)

type T struct{}

type F float64

const minus = -1

var Package int = 1

func two() (int, int) { return 1, 2 }

func f(h string, r io.Reader, file *os.File, p *T) {
	var a int = 1           // want `could omit type int from declaration`
	var b bool = true       // want `omit type bool`
	var c int = -1          // want `omit type int`
	var d int = minus       // want `omit type int`
	var e rune = 'a'        // want `omit type rune`
	var g io.Reader = r     // want `omit type io.Reader`
	var i int = len(h)      // want `omit type int`
	var j int = 1 << len(h) // want `omit type int`
	var k bool = p == nil   // want `omit type bool`
	var (
		l int    = 1  // want `omit type int`
		m string = "" // want `omit type string`
	)
	var n, o int = 1, len(h) // want `omit type int`
	var _ int = 1            // want `omit type int`
	var q float64 = 1
	var s error = nil
	var t io.Reader = file
	var u int32 = 'a'
	var v F = 1.5
	var w int64 = 1 << 3
	var x any = 1
	var y, z int = two()
	var zz uint = 1 << uint(len(h))
	_, _, _, _, _, _, _, _, _, _, _ = a, b, c, d, e, g, i, j, k, l, m
	_, _, _, _, _, _, _, _, _, _, _, _ = n, o, q, s, t, u, v, w, x, y, z, zz
}
