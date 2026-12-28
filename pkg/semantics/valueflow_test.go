package semantics

import (
	"cmp"
	"fmt"
	"slices"

	"strings"
	"testing"
)

// trace returns the steps of a value flow, as "kind value in function:line".
func trace(t *testing.T, p *Program, q ValueFlowQuery) []string {
	t.Helper()

	q.Depth = 8
	q.Direction = cmp.Or(q.Direction, Forward)

	got, err := p.ValueFlow(t.Context(), q)
	if err != nil {
		t.Fatal(err)
	}

	var out []string

	for _, s := range got.Steps {
		line := fmt.Sprintf("%s %s at %s:%d", s.Kind, s.Value, strings.TrimPrefix(s.Function, mod), s.Line)
		if s.Callee != "" {
			line = fmt.Sprintf("%s %s of %s at %s:%d", s.Kind, s.Value, strings.TrimPrefix(s.Callee, mod), strings.TrimPrefix(s.Function, mod), s.Line)
		}

		if s.Certainty == Possible {
			line += " ?"
		}

		out = append(out, line)
	}

	return out
}

func TestValueFlow_ForwardThroughCallsFieldsAndReturns(t *testing.T) {
	p := load(t, map[string]string{
		"a/a.go": `package a

import "example.com/w/b"

type Req struct{ User *b.User }

func Handle(u *b.User) *b.User {
	r := &Req{User: u}
	return pass(r)
}

func pass(r *Req) *b.User {
	b.Save(r.User)
	return r.User
}

func Top(u *b.User) {
	got := Handle(u)
	b.Save(got)
}
`,
		"b/b.go": `package b

import "fmt"

type User struct{ Name string }

type Store struct{ last *User }

var Default = &Store{}

func Save(u *User) {
	Default.last = u
	fmt.Println(u)
}

func Last() *User { return Default.last }
`,
	})

	expect(t, trace(t, p, ValueFlowQuery{Symbol: "Handle", Value: "u"}),
		"stored allocation of example.com/w/a.Req at a.go:8.User at a.Handle:8",
		"argument parameter[0].User of a.pass at a.Handle:9",
		"loaded parameter[0].User at a.pass:13",
		"argument parameter[0] of b.Save at a.pass:13",
		"loaded parameter[0].User at a.pass:14",
		"returned result[0] at a.pass:14",
		"result result[0] of a.pass at a.Handle:9",
		"returned result[0] at a.Handle:9",
		"result result[0] of a.Handle at a.Top:18",
		"argument parameter[0] of b.Save at a.Top:19",
		"stored example.com/w/b.Default.last at b.Save:12",
		"converted any at b.Save:13",
		"stored allocation of [1]any at b.go:13[*] at b.Save:13",
		"unknown_code argument of fmt.Println at b.Save:13",
		"loaded example.com/w/b.Default.last at b.Last:16 ?",
		"returned result[0] at b.Last:16 ?",
	)
}

func TestValueFlow_BackwardToWhereAValueIsMade(t *testing.T) {
	p := load(t, map[string]string{"a/a.go": `package a

type DB struct{ dsn string }

type Svc struct{ db *DB }

func NewDB() *DB { return &DB{} }

func New(db *DB) *Svc { return &Svc{db: db} }

func Main() { s := New(NewDB()); s.Run() }

func (s *Svc) Run() { use(s.db) }

func use(db *DB) {}
`})

	expect(t, trace(t, p, ValueFlowQuery{Symbol: "use", Value: "parameter[0]", Direction: Backward}),
		"argument parameter[0] of a.use at a.Svc.Run:13",
		"loaded receiver.db at a.Svc.Run:13",
		"stored allocation of example.com/w/a.Svc at a.go:9.db at a.New:9",
		"argument parameter[0] of a.New at a.Main:11",
		"result result[0] of a.NewDB at a.Main:11",
		"made allocation of example.com/w/a.DB at a.go:7 at a.NewDB:7",
	)
}

func TestValueFlow_ReturnsGoBackToTheCallTheyCameFrom(t *testing.T) {
	p := load(t, map[string]string{"a/a.go": `package a

type T struct{}

func id(t *T) *T { return t }

func A(t *T) { sinkA(id(t)) }

func B(t *T) { sinkB(id(t)) }

func sinkA(t *T) {}

func sinkB(t *T) {}
`})

	for _, step := range trace(t, p, ValueFlowQuery{Symbol: "A", Value: "t"}) {
		if strings.Contains(step, "sinkB") || strings.Contains(step, "a.B") {
			t.Errorf("follows a value of A into B: %s", step)
		}
	}
}

func TestValueFlow_LocalAssignmentsPhisConversionsAndClosures(t *testing.T) {
	p := load(t, map[string]string{"a/a.go": `package a

type T struct{}

type I interface{ M() }

func (*T) M() {}

func Phi(a, b *T, c bool) *T {
	x := a
	if c {
		x = b
	}
	return x
}

func Iface(a *T) *T {
	var i I = a
	t := i.(*T)
	return t
}

func Pointer(a *T) *T {
	p := new(*T)
	*p = a
	return *p
}

func Captured(a *T) {
	f := func() { sink(a) }
	f()
}

func sink(t *T) {}
`})

	expect(t, trace(t, p, ValueFlowQuery{Symbol: "Phi", Value: "a"}), "merged x at a.Phi:10 ?", "returned result[0] at a.Phi:14 ?")
	expect(t, trace(t, p, ValueFlowQuery{Symbol: "Iface", Value: "a"}),
		"converted example.com/w/a.I at a.Iface:19", "converted *example.com/w/a.T at a.Iface:19", "returned result[0] at a.Iface:20")
	expect(t, trace(t, p, ValueFlowQuery{Symbol: "Pointer", Value: "a"}),
		"stored allocation of *example.com/w/a.T at a.go:24 at a.Pointer:25",
		"loaded allocation of *example.com/w/a.T at a.go:24 at a.Pointer:26", "returned result[0] at a.Pointer:26")
	expect(t, trace(t, p, ValueFlowQuery{Symbol: "Captured", Value: "a"}),
		"stored allocation of *example.com/w/a.T at a.go:29 at a.Captured:29",
		"captured captured a of a.Captured$1 at a.Captured:30", "loaded captured a at a.Captured$1:30",
		"argument parameter[0] of a.sink at a.Captured$1:30")
}

func TestValueFlow_StopsAtDepthAndLimit(t *testing.T) {
	p := load(t, map[string]string{"a/a.go": `package a

type T struct{}

func A(t *T) { b(t) }

func b(t *T) { c(t) }

func c(t *T) { d(t) }

func d(t *T) { d(t) }
`})

	for _, q := range []ValueFlowQuery{{Symbol: "A", Value: "t", Direction: Forward, Depth: 1}, {Symbol: "A", Value: "t", Direction: Forward, Depth: 9, Limit: 1}} {
		got, err := p.ValueFlow(t.Context(), q)
		if err != nil {
			t.Fatal(err)
		}

		if len(got.Steps) != 1 || !got.Truncated {
			t.Errorf("%+v: %d steps, truncated %v", q, len(got.Steps), got.Truncated)
		}
	}
}

func TestValueFlow_StartsAtAFieldAndRejectsWhatIsNotThere(t *testing.T) {
	p := load(t, map[string]string{"a/a.go": `package a

type In struct{ N *int }

type T struct{ In In }

func F(t *T) *int { return t.In.N }
`})

	expect(t, trace(t, p, ValueFlowQuery{Symbol: "F", Value: "t.In.N"}), "loaded parameter[0].In.N at a.F:7", "returned result[0] at a.F:7")

	for value, want := range map[string]string{
		"x": "no parameter", "parameter[3]": "no parameter", "result[1]": "no result", "receiver": "no receiver", "t.Nope": "no field Nope", "": "value",
	} {
		_, err := p.ValueFlow(t.Context(), ValueFlowQuery{Symbol: "F", Value: value, Direction: Forward, Depth: 1})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: error %v, want one naming %q", value, err, want)
		}
	}
}

const flowSource = `package a

type T struct{ N int }

type Req struct{ U, V *T }

type S struct{ Items []*T }

type C struct{}

func (c *C) M(t *T) *T { return t }

type CO struct{ *C }

type J interface{ M(*T) *T }

func use(t *T) {}

func Var(us ...*T) { for _, u := range us { use(u) } }

func Variadic(u *T) { Var(u) }

func Spread(u *T) { Var([]*T{u}...) }

func Append(l []*T, u *T) { l = append(l, u); use(l[0]) }

func (s *S) Add(u *T) { s.Items = append(s.Items, u) }

func (s *S) Use() { use(s.Items[0]) }

func AddUse(s *S, u *T) { s.Add(u); s.Use() }

func Copy(u *T) { a := []*T{u}; b := make([]*T, 1); copy(b, a); use(b[0]) }

func Keys(u *T) { m := map[*T]bool{u: true}; for k := range m { use(k) } }

func Promoted(t *T) { var j J = CO{&C{}}; use(j.M(t)) }

func Either(a, b *T, c bool) *T { x := &Req{}; if c { x.U = a } else { x.U = b }; return x.U }

func Two(a, b *T) *T { r := a; if a.N > 1 { r = b }; return r }
`

func TestValueFlow_ThroughSlicesAndMapKeys(t *testing.T) {
	p := load(t, map[string]string{"a/a.go": flowSource})

	for _, name := range []string{"Variadic", "Spread", "Append", "AddUse", "Copy", "Keys", "Promoted"} {
		value := "u"
		if name == "Promoted" {
			value = "t"
		}

		steps := trace(t, p, ValueFlowQuery{Symbol: name, Value: value})
		if !slices.ContainsFunc(steps, func(s string) bool { return strings.HasPrefix(s, "argument parameter[0] of a.use at ") }) {
			t.Errorf("%s: does not get to use:\n  %s", name, strings.Join(steps, "\n  "))
		}
	}

	back := trace(t, p, ValueFlowQuery{Symbol: "use", Value: "t", Direction: Backward})
	for _, want := range []string{"parameter parameter[0] at a.Variadic:21", "parameter parameter[1] at a.Append:25", "parameter parameter[0] at a.Copy:33", "parameter parameter[0] at a.Keys:35"} {
		if !slices.ContainsFunc(back, func(s string) bool { return strings.HasPrefix(s, want) }) {
			t.Errorf("no step %q backward in\n  %s", want, strings.Join(back, "\n  "))
		}
	}
}

func TestValueFlow_WrappersAreFollowedAndNotShown(t *testing.T) {
	p := load(t, map[string]string{"a/a.go": flowSource})

	expect(t, trace(t, p, ValueFlowQuery{Symbol: "C.M", Value: "t", Direction: Backward}),
		"argument parameter[0] of a.C.M at a.Promoted:37", "parameter parameter[0] at a.Promoted:37")
	expect(t, trace(t, p, ValueFlowQuery{Symbol: "C.M", Value: "t"}),
		"returned result[0] at a.C.M:11", "result result[0] of a.C.M at a.Promoted:37", "argument parameter[0] of a.use at a.Promoted:37")
}

func TestValueFlow_BackwardAlternativesArePotentialAndNamed(t *testing.T) {
	p := load(t, map[string]string{"a/a.go": flowSource})

	expect(t, trace(t, p, ValueFlowQuery{Symbol: "Either", Value: "result[0]", Direction: Backward}),
		"loaded allocation of example.com/w/a.Req at a.go:39.U at a.Either:39 ?",
		"stored allocation of example.com/w/a.Req at a.go:39.U at a.Either:39 ?",
		"stored allocation of example.com/w/a.Req at a.go:39.U at a.Either:39 ?",
		"parameter parameter[0] at a.Either:39 ?", "parameter parameter[1] at a.Either:39 ?")
	expect(t, trace(t, p, ValueFlowQuery{Symbol: "Two", Value: "result[0]", Direction: Backward}),
		"merged r at a.Two:41 ?", "parameter parameter[0] at a.Two:41 ?", "parameter parameter[1] at a.Two:41 ?")
}

func TestValueFlow_StartsAtTheElementsOfAParameter(t *testing.T) {
	p := load(t, map[string]string{"a/a.go": flowSource})

	expect(t, trace(t, p, ValueFlowQuery{Symbol: "Var", Value: "parameter[0][*]"}),
		"loaded parameter[0][*] at a.Var:19 ?", "argument parameter[0] of a.use at a.Var:19 ?")
}

func TestValueFlow_IsTheSameEveryTime(t *testing.T) {
	src := "package a\n\ntype T struct{}\n\nfunc sink(t *T) {}\n"
	for i := range 8 {
		src += fmt.Sprintf("\nfunc F%d(t *T) { sink(t) }\n", i)
	}

	first := ""

	for range 5 {
		p := load(t, map[string]string{"a/a.go": src})

		got, err := p.ValueFlow(t.Context(), ValueFlowQuery{Symbol: "sink", Value: "t", Direction: Backward, Depth: 3, Limit: 3})
		if err != nil {
			t.Fatal(err)
		}

		var order []string
		for _, s := range got.Steps {
			order = append(order, s.Function)
		}

		now := strings.Join(order, " ")
		if first == "" {
			first = now
		}

		if now != first {
			t.Fatalf("got %s, then %s", first, now)
		}
	}
}
