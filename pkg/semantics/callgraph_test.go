package semantics

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

const mod = "example.com/w/"

// calls renders the edges around symbol as "caller -> callee mode kind resolution",
// without the module path.
func calls(t *testing.T, p *Program, q CallGraphQuery) []string {
	t.Helper()

	g, err := p.CallGraph(t.Context(), q)
	if err != nil {
		t.Fatal(err)
	}

	var out []string

	for _, c := range g.Calls {
		for _, s := range c.Sites {
			out = append(out, strings.ReplaceAll(fmt.Sprintf("%s -> %s %s %s %s", c.Caller, c.Callee, s.Mode, s.Kind, s.Resolution), mod, ""))
		}
	}

	return out
}

func expect(t *testing.T, got []string, want ...string) {
	t.Helper()
	slices.Sort(got)
	slices.Sort(want)

	if !slices.Equal(got, want) {
		t.Errorf("got\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

func TestCallGraph_DirectMethodDeferredAndGoroutineCalls(t *testing.T) {
	p := load(t, map[string]string{"a/a.go": `package a

import "example.com/w/b"

type T struct{}

func (*T) M() {}

func F(t *T) {
	t.M()
	defer b.G()
	go b.G()
}
`, "b/b.go": "package b\n\nfunc G() { h() }\n\nfunc h() {}\n"})

	expect(t, calls(t, p, CallGraphQuery{Symbol: "F", Direction: Callees, Depth: 1}),
		"a.F -> a.T.M call static exact",
		"a.F -> b.G defer static exact",
		"a.F -> b.G go static exact",
	)
	expect(t, calls(t, p, CallGraphQuery{Symbol: "h", Direction: Callers, Depth: 2}),
		"b.G -> b.h call static exact",
		"a.F -> b.G defer static exact",
		"a.F -> b.G go static exact",
	)
}

func TestCallGraph_InterfaceDispatch(t *testing.T) {
	p := load(t, map[string]string{"a/a.go": `package a

type Store interface{ Save() }

type Mem struct{}

func (Mem) Save() {}

type Disk struct{}

func (*Disk) Save() {}

type Unused struct{}

func (Unused) Save() {}

type Svc struct{ s Store }

func New(s Store) *Svc { return &Svc{s: s} }

func (v *Svc) Run() { v.s.Save() }

func Wire() { New(Mem{}).Run(); New(&Disk{}).Run() }

func Known() {
	var s Store = Mem{}
	s.Save()
}
`})

	// Unused never becomes a Store.
	expect(t, calls(t, p, CallGraphQuery{Symbol: "Svc.Run", Direction: Callees, Depth: 1}),
		"a.Svc.Run -> a.Mem.Save call interface potential",
		"a.Svc.Run -> a.Disk.Save call interface potential",
	)
	expect(t, calls(t, p, CallGraphQuery{Symbol: "Known", Direction: Callees, Depth: 1}),
		"a.Known -> a.Mem.Save call interface exact",
	)
	expect(t, calls(t, p, CallGraphQuery{Symbol: "Unused.Save", Direction: Callers, Depth: 1}))
}

func TestCallGraph_InterfaceNothingIsConvertedToFallsBackToImplementations(t *testing.T) {
	p := load(t, map[string]string{"a/a.go": `package a

type Store interface{ Save() }

type Mem struct{}

func (Mem) Save() {}

func Run(s Store) { s.Save() }
`})

	g, err := p.CallGraph(t.Context(), CallGraphQuery{Symbol: "Run", Direction: Callees, Depth: 1})
	if err != nil {
		t.Fatal(err)
	}

	if len(g.Calls) != 1 || g.Calls[0].Callee != mod+"a.Mem.Save" {
		t.Fatalf("calls = %+v", g.Calls)
	}

	s := g.Calls[0].Sites[0]
	if s.Resolution != Potential || s.Basis != BasisImplements || !s.Open {
		t.Errorf("site = %+v, want a potential, open one known from the method set", s)
	}
}

func TestCallGraph_FunctionValuesAndClosures(t *testing.T) {
	p := load(t, map[string]string{"a/a.go": `package a

func one() {}
func two() {}

func apply(f func()) { f() }

func Dynamic() { apply(one); apply(two) }

func Branch(b bool) {
	f := one
	if b {
		f = two
	}
	f()
}

func Closure() {
	x := 0
	func() { x++; one() }()
}

func Foreign(f func()) { f() }

type H struct{ cb func(int) int }

func (h *H) Call() { h.cb(1) }
`})

	expect(t, calls(t, p, CallGraphQuery{Symbol: "apply", Direction: Callees, Depth: 1}),
		"a.apply -> a.one call func_value potential",
		"a.apply -> a.two call func_value potential",
	)
	expect(t, calls(t, p, CallGraphQuery{Symbol: "Branch", Direction: Callees, Depth: 1}),
		"a.Branch -> a.one call func_value potential",
		"a.Branch -> a.two call func_value potential",
	)
	expect(t, calls(t, p, CallGraphQuery{Symbol: "Closure", Direction: Callees, Depth: 2}),
		"a.Closure -> a.Closure$1 call closure exact",
		"a.Closure$1 -> a.one call static exact",
	)

	for _, symbol := range []string{"Foreign", "H.Call"} {
		g, err := p.CallGraph(t.Context(), CallGraphQuery{Symbol: symbol, Direction: Callees, Depth: 1})
		if err != nil {
			t.Fatal(err)
		}

		if len(g.Calls) != 0 || len(g.Unresolved) != 1 || g.Unresolved[0].Site.Resolution != Unresolved || g.Unresolved[0].Site.Line == 0 {
			t.Errorf("%s: calls %+v, unresolved %+v", symbol, g.Calls, g.Unresolved)
		}
	}
}

func TestCallGraph_CallbackHandedToCodeWithoutBody(t *testing.T) {
	p := load(t, map[string]string{"a/a.go": `package a

import "sort"

func F(x []int) { sort.Slice(x, func(i, j int) bool { return less(x[i], x[j]) }) }

func less(a, b int) bool { return a < b }
`})

	expect(t, calls(t, p, CallGraphQuery{Symbol: "F", Direction: Callees, Depth: 2}),
		"a.F -> sort.Slice call static exact",
		"a.F -> a.F$1 call callback potential",
		"a.F$1 -> a.less call static exact",
	)
}

func TestCallGraph_WrappersAreSeenThrough(t *testing.T) {
	p := load(t, map[string]string{"a/a.go": `package a

type Base struct{}

func (Base) M() {}

type Outer struct{ *Base }

type I interface{ M() }

func Promoted() { var i I = Outer{&Base{}}; i.M() }

func Value(b Base) { f := b.M; f() }

func Expr(b Base) { f := Base.M; f(b) }
`})

	expect(t, calls(t, p, CallGraphQuery{Symbol: "Base.M", Direction: Callers, Depth: 1}),
		"a.Promoted -> a.Base.M call interface exact",
		"a.Value -> a.Base.M call closure exact",
		"a.Expr -> a.Base.M call static exact",
	)
}

func TestCallGraph_Recursion(t *testing.T) {
	p := load(t, map[string]string{"a/a.go": `package a

func even(n int) bool { return n == 0 || odd(n-1) }
func odd(n int) bool  { return n != 0 && even(n-1) }
func self() { self() }
`})

	expect(t, calls(t, p, CallGraphQuery{Symbol: "even", Direction: Callees, Depth: 10}),
		"a.even -> a.odd call static exact",
		"a.odd -> a.even call static exact",
	)
	expect(t, calls(t, p, CallGraphQuery{Symbol: "self", Direction: Callers, Depth: 10}),
		"a.self -> a.self call static exact",
	)
}

func TestCallGraph_GenericInstancesAreOneFunction(t *testing.T) {
	p := load(t, map[string]string{"a/a.go": `package a

type Namer interface{ Name() string }

type A struct{}

func (A) Name() string { return "" }

type B struct{}

func (B) Name() string { return "" }

func Show[T Namer](v T) string { return v.Name() }

func F() { Show(A{}); Show(B{}) }

type List[T any] struct{ items []T }

func (l *List[T]) Add(v T) { l.items = append(l.items, v); grow() }

func grow() {}

func G() { var l List[int]; l.Add(1) }

func Never[T Namer](v T) { v.Name() }
`})

	expect(t, calls(t, p, CallGraphQuery{Symbol: "F", Direction: Callees, Depth: 2}),
		"a.F -> a.Show call static exact",
		"a.F -> a.Show call static exact",
		"a.Show -> a.A.Name call static potential",
		"a.Show -> a.B.Name call static potential",
	)
	expect(t, calls(t, p, CallGraphQuery{Symbol: "grow", Direction: Callers, Depth: 2}),
		"a.List.Add -> a.grow call static exact",
		"a.G -> a.List.Add call static exact",
	)

	g, err := p.CallGraph(t.Context(), CallGraphQuery{Symbol: "Never", Direction: Callees, Depth: 1})
	if err != nil {
		t.Fatal(err)
	}

	for _, c := range g.Calls {
		if c.Sites[0].Resolution == Exact {
			t.Errorf("a call of a type parameter's method is exact in a function without instances: %+v", c)
		}
	}
}

func TestCallGraph_DepthAndScopeBoundTheTraversal(t *testing.T) {
	p := load(t, map[string]string{
		"a/a.go": "package a\n\nimport \"example.com/w/b\"\n\nfunc A() { b.B() }\n",
		"b/b.go": "package b\n\nimport \"example.com/w/c\"\n\nfunc B() { c.C() }\n",
		"c/c.go": "package c\n\nfunc C() { d() }\n\nfunc d() {}\n",
	})

	expect(t, calls(t, p, CallGraphQuery{Symbol: "A", Direction: Callees, Depth: 2}),
		"a.A -> b.B call static exact", "b.B -> c.C call static exact")
	expect(t, calls(t, p, CallGraphQuery{Symbol: "A", Direction: Callees, Depth: 9, Scope: []string{mod + "a", mod + "b"}}),
		"a.A -> b.B call static exact", "b.B -> c.C call static exact")
}

func TestCallGraph_LimitReportsTruncation(t *testing.T) {
	p := load(t, map[string]string{"a/a.go": "package a\n\nfunc F() { b(); c() }\n\nfunc b() { c() }\n\nfunc c() {}\n"})

	g, err := p.CallGraph(t.Context(), CallGraphQuery{Symbol: "F", Direction: Callees, Depth: 5, Limit: 1})
	if err != nil {
		t.Fatal(err)
	}

	if len(g.Calls) != 1 || !g.Truncated {
		t.Errorf("%d calls, truncated %v", len(g.Calls), g.Truncated)
	}
}

func TestCallGraph_SymbolErrors(t *testing.T) {
	p := load(t, map[string]string{
		"a/a.go": "package a\n\ntype T struct{}\n\nfunc (T) M() {}\n\nfunc F() {}\n\ntype I interface{ Do() }\n",
		"b/b.go": "package b\n\ntype U struct{}\n\nfunc (U) M() {}\n\nfunc F() {}\n",
	})

	for symbol, want := range map[string]string{
		"F":    "ambiguous",
		"M":    "ambiguous",
		"Nope": "not found",
		"I.Do": "interface method",
	} {
		_, err := p.CallGraph(t.Context(), CallGraphQuery{Symbol: symbol, Direction: Callees, Depth: 1})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", symbol, err, want)
		}
	}

	for _, q := range []CallGraphQuery{{Symbol: "F", Package: mod + "b"}, {Symbol: mod + "b.F"}, {Symbol: mod + "b.U.M"}, {Symbol: "T.M"}} {
		q.Direction, q.Depth = Callees, 1

		_, err := p.CallGraph(t.Context(), q)
		if err != nil {
			t.Errorf("%+v: %v", q, err)
		}
	}
}

func TestCallGraph_TestsOnlyWhenIncluded(t *testing.T) {
	v := loadView(t, map[string]string{
		"a/a.go":      "package a\n\nfunc F() { g() }\n\nfunc g() {}\n",
		"a/a_test.go": "package a\n\nfunc helper() { F() }\n",
		"a/x_test.go": "package a_test\n\nimport \"example.com/w/a\"\n\nfunc ext() { a.F() }\n",
	})
	q := CallGraphQuery{Symbol: "F", Package: mod + "a", Direction: Callers, Depth: 1}

	expect(t, calls(t, program(t, v, false), q))
	expect(t, calls(t, program(t, v, true), q),
		"a.helper -> a.F call static exact",
		"a_test.ext -> a.F call static exact",
	)
	// The variant with tests is a second copy of the package.
	expect(t, calls(t, program(t, v, true), CallGraphQuery{Symbol: "g", Direction: Callers, Depth: 1}),
		"a.F -> a.g call static exact")
}

func TestCallGraph_IsDeterministic(t *testing.T) {
	files := map[string]string{"a/a.go": `package a

type I interface{ M(I) }

type A struct{}

func (A) M(i I) { i.M(A{}); f(i.M) }

type B struct{}

func (*B) M(i I) { i.M(&B{}); f(func(I) { i.M(nil) }) }

func f(g func(I)) { g(A{}); g(&B{}) }
`}

	var first *CallGraph

	for range 5 {
		g, err := load(t, files).CallGraph(t.Context(), CallGraphQuery{Symbol: "f", Direction: Callees, Depth: 9})
		if err != nil {
			t.Fatal(err)
		}

		for i := range g.Functions {
			g.Functions[i].File = ""
		}

		for _, c := range g.Calls {
			for i := range c.Sites {
				c.Sites[i].File = ""
			}
		}

		if first == nil {
			first = g
		}

		if !reflect.DeepEqual(first, g) {
			t.Fatalf("differs:\n%+v\n%+v", first, g)
		}
	}
}

func TestCallGraph_UnresolvedCallInsideAWrapperIsReported(t *testing.T) {
	p := load(t, map[string]string{"a/a.go": `package a

type Store interface{ Save() }

type Outer struct{ Store }

func F(o Outer) { var s Store = o; s.Save() }
`})

	g, err := p.CallGraph(t.Context(), CallGraphQuery{Symbol: "F", Direction: Callees, Depth: 1})
	if err != nil {
		t.Fatal(err)
	}

	if len(g.Calls) != 0 || len(g.Unresolved) != 1 || !strings.Contains(g.Unresolved[0].Callee, "Store).Save") {
		t.Errorf("calls %+v, unresolved %+v", g.Calls, g.Unresolved)
	}
}

func TestCallGraph_ManyWrappersOfOneInterfaceAreSeenThroughOnce(t *testing.T) {
	var src strings.Builder

	src.WriteString("package a\n\ntype Store interface{ Get() }\n\ntype Real struct{}\n\nfunc (Real) Get() {}\n\nfunc Use(s Store) { s.Get() }\n")

	for i := range 12 {
		fmt.Fprintf(&src, "\ntype W%d struct{ Store }\n\nfunc New%d(s Store) Store { return W%d{s} }\n", i, i, i)
	}

	p := load(t, map[string]string{"a/a.go": src.String()})

	expect(t, calls(t, p, CallGraphQuery{Symbol: "Use", Direction: Callees, Depth: 1}), "a.Use -> a.Real.Get call interface potential")
}

func TestCallGraph_InstancesThatCallDifferentFunctionsAreNotExact(t *testing.T) {
	p := load(t, map[string]string{"a/a.go": `package a

type T struct{ N int }

type X interface{ Touch(*T) }

type A struct{}

func (A) Touch(t *T) { t.N = 1 }

type B struct{}

func (B) Touch(*T) {}

func Do[V X](x V, t *T) { x.Touch(t) }

func Use(t *T) { Do(A{}, t); Do(B{}, t) }
`})

	got, err := p.CallGraph(t.Context(), CallGraphQuery{Symbol: "Do", Direction: Callees, Depth: 1})
	if err != nil {
		t.Fatal(err)
	}

	for _, c := range got.Calls {
		if c.Sites[0].Resolution != Potential {
			t.Errorf("%s is %s", c.Callee, c.Sites[0].Resolution)
		}
	}

	if len(got.Calls) != 2 {
		t.Errorf("got %d calls", len(got.Calls))
	}

	expect(t, effectsOf(t, p, "Do"), "WRITE parameter[1].N ? via a.A.Touch")
}
