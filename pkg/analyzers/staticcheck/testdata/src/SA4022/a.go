package a

type t struct{ n int }

func f(x int, s t) {
	_ = &x == nil   // want `the address of a variable cannot be nil`
	_ = &s.n != nil // want `the address of a variable cannot be nil`
	var p *int
	_ = p == nil
	_ = &p == nil // want `the address of a variable cannot be nil`
}
