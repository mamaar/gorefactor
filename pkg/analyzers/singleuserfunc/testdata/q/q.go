package q

import "example.com/singleuserfunc/p"

func Taken() {
	p.Free(1)
	p.Taken()
	p.Kept()
	p.Shared()
}
