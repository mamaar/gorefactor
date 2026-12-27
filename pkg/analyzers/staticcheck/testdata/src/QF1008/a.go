package a

type in struct{ X, Y int }

func (in) M() {}

func (*in) P() {}

type mid struct{ in }

type out struct {
	*mid
	Y int
}

type a1 struct{ Z int }
type b1 struct{ Z int }
type amb struct {
	a1
	b1
}

type g[T any] struct{ V T }
type h struct{ g[int] }

type hidden struct {
	in
	X int
}

type deep struct{ X int }
type shallow struct{ deep }
type both struct {
	deep
	via struct{ shallow }
}

func f(o out, a amb, m mid, gs h, b both) {
	_ = o.mid.in.X // want `could remove embedded field "mid" from selector` `could remove embedded field "in" from selector`
	_ = o.mid.X    // want `field "mid"`
	_ = o.in.X     // want `field "in"`
	o.mid.in.M()   // want `field "mid"` `field "in"`
	m.in.M()       // want `field "in"`
	m.in.P()       // want `field "in"`
	_ = gs.g.V     // want `field "g"`
	_ = o.Y
	_ = a.a1.Z
	_ = a.b1.Z
	_ = b.via.X
	_ = b.deep.X // want `field "deep"`
	_ = hidden{}.in.X
}

func own(m mid) {
	_ = m.in.Y // want `field "in"`
}
