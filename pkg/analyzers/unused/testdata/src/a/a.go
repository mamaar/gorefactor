package a

import (
	"fmt"
	"unsafe"
)

const (
	a1 = iota
	a2
	a3
)

const (
	b1 = 1
	b2 = 2

	b3 = 3 // want `const b3 is unused`
	// a comment does not end a group
	b4 = 4 // want `const b4 is unused`
)

const (
	c1 = 1 // want `const c1 is unused`
	c2     // want `const c2 is unused`
)

var _ = []int{a2, b1}

var (
	v1     = 1    // want `var v1 is unused`
	v2     = v1   // want `var v2 is unused`
	v3, v4 = 1, 2 // want `var v3 is unused`
)

var _ = v4

func f1()        { f2() }        // want `func f1 is unused`
func f2()        {}              // want `func f2 is unused`
func recursive() { recursive() } // want `func recursive is unused`

var _ = func() { f3() }

func f3() {}

func _() { f4() }

func f4() {}

func init() {}

func main() {} // want `func main is unused`

//go:linkname linked runtime.linked
func linked() {}

type dead struct{ a int } // want `type dead is unused`

func (dead) m()  {} // want `func dead\.m is unused`
func (*dead) M() {} // want `func \(\*dead\)\.M is unused`

type live struct{ a, b int } // want `field a is unused` `field b is unused`

func (live) m() {} // want `func live\.m is unused`
func (live) M() {}
func (live) n() {}

type N interface{ n() }

type iq interface{ q() } // want `type iq is unused`

type queried struct{}

func (queried) q() {}

var _ queried

func Live(x live) {}

type fields struct {
	read, written, keyed, unused, addr, inc, comp int // want `field unused is unused`
	_                                             int
}

func use(...any) {}

func Fields() {
	var x fields
	use(x.read)
	x.written = 1
	x.inc++
	x.comp += 1
	p := &x.addr
	use(p)
	_ = fields{keyed: 1}
}

type positional struct{ a, b int }

var _ = positional{1, 2}

var _ = []*elided{{1}}

type elided struct{ a int }

type from struct{ a, b int } // want `field b is unused`
type to struct{ a, b int }   // want `field b is unused`

func Convert(x from) { use(to(x).a) }

type raw struct{ a int }

func Raw(p *raw) unsafe.Pointer { return unsafe.Pointer(p) }

type compared struct{ a int } // want `field a is unused`

func Compare(x, y compared) bool { return x == y }

type Outer struct {
	unexp   int // want `field unexp is unused`
	Exp     int
	empty   // want `field empty is unused`
	*hidden // want `field hidden is unused`
	promoted
	fmt.Stringer
	anon struct{ deep int } // want `field anon is unused`
}

type empty struct{}  // want `type empty is unused`
type hidden struct{} // want `type hidden is unused`

func (hidden) hi() {} // want `func hidden\.hi is unused`

type promoted struct{ Field int }

type base struct{}

func (base) secret() {}

type derived struct{ base }

type secretive interface{ secret() }

func Secret() {
	var s secretive = derived{}
	s.secret()
}

type generic[T any] struct {
	v T
	w int // want `field w is unused`
}

func (g generic[T]) get() T { return g.v }
func (g generic[T]) other() {} // want `func generic\[T\]\.other is unused`

func Generic() { generic[int]{}.get() }

type getter[T any] interface{ get2() T }

type impl struct{}

func (impl) get2() int { return 0 }

func Get[T any](g getter[T]) {}

func Instantiate() { Get[int](impl{}) }

type alias = live // want `type alias is unused`

type list []elem // want `type list is unused`
type elem int    // want `type elem is unused`

type node struct{ next *node } // want `type node is unused`

func Local() {
	type local struct{ x int } // want `field x is unused`
	type gone int              // want `type gone is unused`
	const lc = 1               // want `const lc is unused`
	const used = 2
	use(used)
	var _ local
	var y struct{ u, v int }
	y.u = 1
}

// Neighbouring variables are used one by one.
var (
	used      = 1
	neighbour = 2 // want `var neighbour is unused`
)

var _ = used

// What a function declares goes with it.
func gone() { // want `func gone is unused`
	const c = 1
	type t struct{ a int }
}

type noCopy struct{}

func (*noCopy) Lock()   {}
func (*noCopy) Unlock() {}

type Guarded struct{ guard noCopy }

var (
	assigned    int // want `var assigned is unused`
	incremented int // want `var incremented is unused`
	indexed     [1]int
	read        int
)

func Assign() {
	assigned = read
	incremented++
	indexed[0] += 1
}
