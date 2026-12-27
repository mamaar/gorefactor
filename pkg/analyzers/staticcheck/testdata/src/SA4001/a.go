package a

func f(p *int, x int) {
	_ = &*p // want `&\*x will be simplified to x`
	_ = *&x // want `\*&x will be simplified to x`
	_ = *p
	_ = &x
	_ = &(*p) // want `&\*x will be simplified to x`
	_ = *(&x) // want `\*&x will be simplified to x`
}
