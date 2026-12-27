package a

import "testing"

type n struct{ N int }

func f(b *testing.B, x n) {
	b.N = 1  // want `should not assign to b.N`
	b.N++    // want `should not assign to b.N`
	b.N += 2 // want `should not assign to b.N`
	x.N = 1
	for i := 0; i < b.N; i++ {
	}
}
