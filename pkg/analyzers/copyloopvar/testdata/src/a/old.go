//go:build go1.21

package a

func old(xs []int) {
	for _, v := range xs {
		v := v
		use(v)
	}
}
