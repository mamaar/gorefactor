package semantics

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func summaryOf(t *testing.T, p *Program, symbol string) *Summary {
	t.Helper()

	s, err := p.Summary(t.Context(), symbol, "")
	if err != nil {
		t.Fatal(err)
	}

	return s
}

// effectsOf renders the effects of symbol as "OP target", with " ?" for a
// potential one, " via callee" for one reached through a call and " go" for
// one in a goroutine.
func effectsOf(t *testing.T, p *Program, symbol string) []string {
	t.Helper()

	var out []string

	for _, e := range summaryOf(t, p, symbol).Effects {
		s := strings.ToUpper(string(e.Op)) + " " + e.Target
		if e.Certainty == Possible {
			s += " ?"
		}

		if len(e.Chain) > 0 {
			s += " via " + e.Chain[0].Callee
		}

		if e.Concurrent {
			s += " go"
		}

		out = append(out, strings.ReplaceAll(s, mod, ""))
	}

	return out
}

func unknownOf(t *testing.T, p *Program, symbol string) []string {
	t.Helper()

	var out []string
	for _, u := range summaryOf(t, p, symbol).Unknown {
		out = append(out, strings.ReplaceAll(strings.TrimSpace(fmt.Sprintf("%s %s", u.Reason, u.Target)), mod, ""))
	}

	return out
}

func TestEffects_FieldsOfAParameter(t *testing.T) {
	p := load(t, map[string]string{"billing/billing.go": `package billing

type Address struct{ City string }

type Invoice struct {
	Total  int
	Status string
	To     *Address
	From   Address
}

func Charge(inv *Invoice) {
	if inv.Total > 0 {
		inv.Status = "charged"
	}
}

func AddressOnly(inv *Invoice) *int { return &inv.Total }

func Nested(inv *Invoice) { inv.To.City = inv.From.City }

func ByValue(inv Invoice) int { inv.Status = "x"; inv.To.City = "y"; return inv.Total }

func Whole(inv *Invoice) { *inv = Invoice{} }

func Pointer(n *int) { *n++ }

func (inv *Invoice) Pay(by *Invoice) { inv.Status = by.Status }
`})

	expect(t, effectsOf(t, p, "Charge"), "READ parameter[0].Total", "WRITE parameter[0].Status")
	expect(t, effectsOf(t, p, "AddressOnly"))
	expect(t, effectsOf(t, p, "Nested"),
		"READ parameter[0].To", "READ parameter[0].From.City", "WRITE parameter[0].To.City")
	// The copy is the function's own, what it points to is not.
	expect(t, effectsOf(t, p, "ByValue"),
		"READ parameter[0].Total", "READ parameter[0].To", "WRITE parameter[0].To.City")
	expect(t, effectsOf(t, p, "Whole"), "WRITE *parameter[0]")
	expect(t, effectsOf(t, p, "Pointer"), "READ *parameter[0]", "WRITE *parameter[0]")
	expect(t, effectsOf(t, p, "Invoice.Pay"), "READ parameter[0].Status", "WRITE receiver.Status")
}

func TestEffects_GlobalsMapsSlicesAndChannels(t *testing.T) {
	p := load(t, map[string]string{"a/a.go": `package a

var count int
var table = map[string]int{}

type S struct {
	M  map[string]int
	L  []int
	Ch chan int
	A  [4]int
}

func Global() { count++; table["a"] = 1 }

func Map(s *S) { s.M["k"] = 1; delete(s.M, "k") }

func Slice(l []int, i int) { l[i] = l[0] }

func Array(s *S) { s.A[1] = 2 }

func Append(s *S) { s.L = append(s.L, 1) }

func Copy(dst, src []int) { copy(dst, src) }

func Clear(m map[string]int) { clear(m) }

func Range(m map[string]int) (n int) {
	for _, v := range m {
		n += v
	}
	return n
}

func Channels(s *S, in <-chan int) { s.Ch <- <-in; close(s.Ch) }

func Local() []int { l := make([]int, 3); l[0] = 1; m := map[int]int{}; m[1] = 2; return l }
`})

	expect(t, effectsOf(t, p, "Global"), "READ a.count", "WRITE a.count", "READ a.table", "WRITE a.table[*]")
	expect(t, effectsOf(t, p, "Map"), "READ parameter[0].M", "WRITE parameter[0].M[*]")
	expect(t, effectsOf(t, p, "Slice"), "READ parameter[0][*]", "WRITE parameter[0][*]")
	expect(t, effectsOf(t, p, "Array"), "WRITE parameter[0].A[*]")
	// append may write into the spare capacity of the array it was given.
	expect(t, effectsOf(t, p, "Append"), "READ parameter[0].L", "WRITE parameter[0].L", "WRITE parameter[0].L[*] ?")
	expect(t, effectsOf(t, p, "Copy"), "READ parameter[1][*]", "WRITE parameter[0][*]")
	expect(t, effectsOf(t, p, "Clear"), "WRITE parameter[0][*]")
	expect(t, effectsOf(t, p, "Range"), "READ parameter[0][*]")
	expect(t, effectsOf(t, p, "Channels"), "READ parameter[0].Ch", "SEND parameter[0].Ch", "RECEIVE parameter[1]", "CLOSE parameter[0].Ch")
	expect(t, effectsOf(t, p, "Local"))

	kinds := map[string]string{}

	for _, fn := range []string{"Global", "Map", "Slice", "Array", "Append"} {
		for _, e := range summaryOf(t, p, fn).Effects {
			if e.Op == Write {
				kinds[fn+" "+strings.ReplaceAll(e.Target, mod, "")] = string(e.Kind)
			}
		}
	}

	want := map[string]string{
		"Global a.count": "global", "Global a.table[*]": "map", "Map parameter[0].M[*]": "map", "Slice parameter[0][*]": "slice",
		"Array parameter[0].A[*]": "array", "Append parameter[0].L": "field", "Append parameter[0].L[*]": "slice",
	}
	if !reflect.DeepEqual(kinds, want) {
		t.Errorf("kinds = %v", kinds)
	}
}

func TestEffects_AliasesAreFollowedAndAmbiguousOnesArePotential(t *testing.T) {
	p := load(t, map[string]string{"a/a.go": `package a

type N struct {
	V    int
	Next *N
}

func Alias(n *N) { m := n; k := &m.V; *k = 1 }

func Either(a, b *N, c bool) {
	n := a
	if c {
		n = b
	}
	n.V = 1
}

func Last(n *N) {
	for n.Next != nil {
		n = n.Next
	}
	n.V = 1
}

func Stored(a, b *N) { a.Next = b; a.Next.V = 1 }

func Boxed(a *N) { var x any = a; x.(*N).V = 1 }
`})

	expect(t, effectsOf(t, p, "Alias"), "WRITE parameter[0].V")
	expect(t, effectsOf(t, p, "Either"), "WRITE parameter[0].V ?", "WRITE parameter[1].V ?")
	expect(t, effectsOf(t, p, "Last"),
		"READ parameter[0].Next ?", "READ parameter[0].Next... ?", "WRITE parameter[0].V ?", "WRITE parameter[0].Next.V ?", "WRITE parameter[0].Next... ?")
	expect(t, effectsOf(t, p, "Stored"),
		"WRITE parameter[0].Next", "READ parameter[0].Next", "WRITE parameter[0].Next.V ?", "WRITE parameter[1].V ?")
	expect(t, effectsOf(t, p, "Boxed"), "WRITE parameter[0].V")
}

func TestSummary_EffectsOfCalleesInTheCallersTerms(t *testing.T) {
	p := load(t, map[string]string{
		"a/a.go": `package a

import "example.com/w/b"

type Order struct{ Item *b.Item }

func Outer(o *Order, n int) { b.Middle(o.Item, n) }

func Fresh() int { i := &b.Item{}; b.Middle(i, 1); return i.N }

func ReadOnly(o *Order) int { return b.Get(o.Item) }
`,
		"b/b.go": `package b

type Item struct{ N int }

var Calls int

func Middle(i *Item, n int) { set(i, n) }

func set(i *Item, n int) { i.N = n; Calls++ }

func Get(i *Item) int { return i.N }
`})

	expect(t, effectsOf(t, p, "Outer"),
		"READ parameter[0].Item", "WRITE parameter[0].Item.N via b.Middle", "READ b.Calls via b.Middle", "WRITE b.Calls via b.Middle")
	expect(t, effectsOf(t, p, "Fresh"), "READ b.Calls via b.Middle", "WRITE b.Calls via b.Middle")
	expect(t, effectsOf(t, p, "ReadOnly"), "READ parameter[0].Item", "READ parameter[0].Item.N via b.Get")

	for _, e := range summaryOf(t, p, "Outer").Effects {
		if e.Op != Write || e.Kind != KindField {
			continue
		}

		// The chain leads to the instruction itself.
		if len(e.Chain) != 2 || e.Chain[1].Callee != mod+"b.set" || !strings.HasSuffix(e.File, "b.go") || e.Line != 9 {
			t.Errorf("evidence = %+v", e)
		}
	}
}

func TestSummary_RecursiveGroupsReachAFixedPoint(t *testing.T) {
	p := load(t, map[string]string{"a/a.go": `package a

type Tree struct {
	L, R *Tree
	N    int
}

func Zero(t *Tree) {
	if t == nil {
		return
	}
	t.N = 0
	Zero(t.L)
	Zero(t.R)
}

type P struct{ A, B int }

func even(p *P, n int) { p.A = n; if n > 0 { odd(p, n-1) } }
func odd(p *P, n int)  { p.B = n; if n > 0 { even(p, n-1) } }

func Call(p *P) { even(p, 3) }

func Build(n int) *Tree { if n == 0 { return nil }; return &Tree{L: Build(n - 1), R: Build(n - 1)} }
`})

	expect(t, effectsOf(t, p, "Call"), "WRITE parameter[0].A via a.even", "WRITE parameter[0].B via a.even")

	got := effectsOf(t, p, "Zero")
	for _, want := range []string{"WRITE parameter[0].N", "READ parameter[0].L", "READ parameter[0].R"} {
		if !slices.Contains(got, want) {
			t.Errorf("Zero: no %q in %q", want, got)
		}
	}

	if !slices.ContainsFunc(got, func(s string) bool { return strings.HasPrefix(s, "WRITE parameter[0].L") }) {
		t.Errorf("Zero does not write below L: %q", got)
	}

	expect(t, effectsOf(t, p, "Build"))
}

func TestSummary_ReturnsAndEscapes(t *testing.T) {
	p := load(t, map[string]string{"a/a.go": `package a

import "errors"

type Dep struct{ N int }

type Svc struct{ dep *Dep }

var last *Dep

func New(d *Dep) *Svc { return &Svc{dep: d} }

func (s *Svc) Dep() *Dep { return s.dep }

func Through(d *Dep) *Dep { return New(d).Dep() }

func Keep(d *Dep) { last = d }

func KeepVia(d *Dep) { Keep(d) }

func Into(s *Svc, d *Dep) { s.dep = d }

func Fail() (*Dep, error) { return nil, errors.New("x") }

func Pick(a, b *Dep, c bool) *Dep { if c { return a }; return b }
`})

	returns := func(symbol string) []string {
		var out []string

		for _, r := range summaryOf(t, p, symbol).Returns {
			for _, o := range r.Origins {
				s := fmt.Sprintf("%d %s", r.Result, o.Value)
				if o.Certainty == Possible {
					s += " ?"
				}

				out = append(out, strings.ReplaceAll(s, mod, ""))
			}
		}

		return out
	}

	expect(t, returns("New"), "0 allocation of a.Svc at a.go:11")
	expect(t, returns("Svc.Dep"), "0 receiver.dep")
	expect(t, returns("Through"), "0 parameter[0]")
	expect(t, returns("Fail"), "1 result of errors.New at a.go:23")
	expect(t, returns("Pick"), "0 parameter[0] ?", "0 parameter[1] ?")

	escapes := func(symbol string) []string {
		var out []string
		for _, e := range summaryOf(t, p, symbol).Escapes {
			out = append(out, fmt.Sprintf("%s to %s", e.Value, e.To))
		}

		return out
	}

	expect(t, escapes("Keep"), "parameter[0] to global")
	expect(t, escapes("KeepVia"), "parameter[0] to global")
	expect(t, escapes("Into"), "parameter[1] to parameter")
	expect(t, escapes("New"), "parameter[0] to result")
	expect(t, escapes("Svc.Dep"), "receiver.dep to result")
}

func TestSummary_ClosuresAndGoroutines(t *testing.T) {
	p := load(t, map[string]string{"a/a.go": `package a

import "sort"

type C struct{ N int }

func Direct(c *C) { func() { c.N++ }() }

func Later(c *C) func() { return func() { c.N = 1 } }

func Async(c *C) { go func() { c.N = 1 }(); go set(c) }

func set(c *C) { c.N = 2 }

func apply(f func()) { f() }

func Indirect(c *C) { apply(func() { c.N = 3 }) }

func Callback(c *C, x []int) { sort.Slice(x, func(i, j int) bool { c.N++; return x[i] < x[j] }) }

func Deferred(c *C) { defer set(c) }

func Bound(c *C) { f := c.inc; f() }

func (c *C) inc() { c.N++ }
`})

	expect(t, effectsOf(t, p, "Direct"), "READ parameter[0].N via a.Direct$1", "WRITE parameter[0].N via a.Direct$1")
	expect(t, effectsOf(t, p, "Direct$1"), "READ captured c", "READ captured c.N", "WRITE captured c.N")
	expect(t, effectsOf(t, p, "Later"))
	expect(t, effectsOf(t, p, "Async"), "WRITE parameter[0].N via a.Async$1 go")
	expect(t, effectsOf(t, p, "Indirect"), "WRITE parameter[0].N ? via a.apply")
	expect(t, effectsOf(t, p, "Deferred"), "WRITE parameter[0].N via a.set")
	expect(t, effectsOf(t, p, "Bound"), "READ parameter[0].N via a.C.inc", "WRITE parameter[0].N via a.C.inc")

	got := effectsOf(t, p, "Callback")
	for _, want := range []string{"WRITE parameter[0].N ? via a.Callback$1", "READ parameter[1][*] ? via a.Callback$1"} {
		if !slices.Contains(got, want) {
			t.Errorf("Callback: no %q in %q", want, got)
		}
	}

	if c := summaryOf(t, p, "Later$1").Captures; len(c) != 1 || c[0] != "c" {
		t.Errorf("captures = %v", c)
	}
}

func TestSummary_InterfaceDispatchIsPotential(t *testing.T) {
	p := load(t, map[string]string{"a/a.go": `package a

type D struct{ N int }

type Sink interface{ Put(*D) }

type W struct{}

func (W) Put(d *D) { d.N = 1 }

type R struct{}

func (R) Put(d *D) { _ = d.N }

func Run(s Sink, d *D) { s.Put(d) }

func Wire() { Run(W{}, &D{}); Run(R{}, &D{}) }

func Sure(d *D) { var s Sink = W{}; s.Put(d) }
`})

	expect(t, effectsOf(t, p, "Run"), "WRITE parameter[1].N ? via a.W.Put", "READ parameter[1].N ? via a.R.Put")
	expect(t, unknownOf(t, p, "Run"), "open_dispatch parameter[0]", "open_dispatch parameter[1]")
	expect(t, effectsOf(t, p, "Sure"), "WRITE parameter[0].N via a.W.Put")
	expect(t, unknownOf(t, p, "Sure"))
}

func TestSummary_UnknownEffects(t *testing.T) {
	p := load(t, map[string]string{"a/a.go": `package a

import (
	"encoding/json"
	"strings"
)

type D struct{ N int; P *D }

func Decode(b []byte, d *D) error { return json.Unmarshal(b, d) }

func Outer(d *D) { _ = Decode(nil, d) }

func Text(s string) string { return strings.ToUpper(s) }

func Hook(d *D, f func(*D)) { f(d) }

func Inside(d *D) { x := struct{ d *D }{d}; json.Marshal(x) }

func Scalar(d *D) { json.Marshal(d.N) }

func Clean(d *D) { d.N = 1 }
`})

	expect(t, unknownOf(t, p, "Decode"), "no_body parameter[0]", "no_body parameter[1]")
	expect(t, unknownOf(t, p, "Outer"), "no_body parameter[0]", "no_body")
	expect(t, unknownOf(t, p, "Text"), "no_body") // it cannot touch a string
	expect(t, unknownOf(t, p, "Hook"), "unresolved parameter[0]", "unresolved parameter[1]")
	expect(t, unknownOf(t, p, "Inside"), "no_body parameter[0]")
	expect(t, unknownOf(t, p, "Scalar"), "no_body")
	expect(t, unknownOf(t, p, "Clean"))
}

func TestSummary_ObjectsFromTwoCallsAreDistinct(t *testing.T) {
	p := load(t, map[string]string{"a/a.go": `package a

type O struct{ P *O; N int }

func New(p *O) *O { return &O{P: p} }

func Two(a, b *O) {
	x := New(a)
	y := New(b)
	_ = x
	y.P.N = 1
}
`})

	expect(t, effectsOf(t, p, "Two"), "WRITE parameter[1].N")
}

func TestSummary_Generics(t *testing.T) {
	p := load(t, map[string]string{"a/a.go": `package a

type Box[T any] struct{ V T; n int }

func (b *Box[T]) Set(v T) { b.V = v }

func Use(b *Box[int], c *Box[string]) { b.Set(1); c.Set("") }

func Unused[T any](b *Box[T], v T) { b.Set(v) }
`})

	expect(t, effectsOf(t, p, "Box.Set"), "WRITE receiver.V")
	expect(t, effectsOf(t, p, "Use"), "WRITE parameter[0].V via a.Box.Set", "WRITE parameter[1].V via a.Box.Set")
	expect(t, effectsOf(t, p, "Unused"), "WRITE parameter[0].V via a.Box.Set")
}

func TestSummary_CountsAndParameters(t *testing.T) {
	p := load(t, map[string]string{"a/a.go": `package a

type D struct{ A, B, C int }

func F(d *D, unused, n int) int { g(d); g(d); h(); return n }

func g(d *D) { d.A = 1; h() }

func h() {}
`})

	s := summaryOf(t, p, "F")
	if s.Calls.Direct != 2 || s.Calls.Transitive != 2 || s.Calls.MaxDepth != 2 {
		t.Errorf("calls = %+v", s.Calls)
	}

	want := []Parameter{
		{Name: "parameter[0]", Variable: "d", Type: "*" + mod + "a.D", Written: []string{"parameter[0].A"}},
		{Name: "parameter[1]", Variable: "unused", Type: "int", Unused: true},
		{Name: "parameter[2]", Variable: "n", Type: "int"},
	}
	if !reflect.DeepEqual(s.Parameters, want) {
		t.Errorf("parameters = %+v", s.Parameters)
	}
}

func TestSummary_IsDeterministic(t *testing.T) {
	files := map[string]string{"a/a.go": `package a

type T struct{ L, R *T; F func(*T); N int }

var root *T

func a(t *T) { b(t.L); t.F(t); root = t }
func b(t *T) { c(t.R); t.N++ }
func c(t *T) { a(t.L); go b(t) }
`}

	render := func() string {
		p := load(t, files)
		s := summaryOf(t, p, "a")

		out, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}

		return strings.ReplaceAll(string(out), filepath.Dir(s.File), "")
	}

	first := render()
	for range 5 {
		got := render()
		if got != first {
			t.Fatalf("differs:\n%s\n%s", first, got)
		}
	}
}

func TestSummary_TwoStoresOfACalleeAreNotOneCertainStore(t *testing.T) {
	p := load(t, map[string]string{"a/a.go": `package a

type O struct{ P *O; N int }

func pick(o, a, b *O, c bool) { o.P = a; if c { o.P = b } }

func New(a, b *O, c bool) *O { o := &O{}; pick(o, a, b, c); return o }

func Use(a, b *O) { New(a, b, true).P.N = 1 }
`})

	expect(t, effectsOf(t, p, "Use"), "WRITE parameter[0].N ?", "WRITE parameter[1].N ?")
}

func TestSummary_CodeThatCannotBeResolvedMayChangeWhatItIsGiven(t *testing.T) {
	p := load(t, map[string]string{"a/a.go": `package a

type T struct{ P *T; N int }

func Use(a *T, f func(*T)) { t := &T{P: a}; f(t); t.P.N = 1 }
`})

	expect(t, effectsOf(t, p, "Use"), "WRITE parameter[0].N ?", "WRITE unknown object... ?")
}

func TestSummary_AClosureHandedToUnknownCodeChangesWhatItAssigns(t *testing.T) {
	p := load(t, map[string]string{"a/a.go": `package a

type T struct{ N int }

func Assigned(a *T, f func(func())) { t := a; f(func() { t = nil }); t.N = 1 }

func Kept(a *T, f func(func())) { t := a; f(func() { println(t) }); t.N = 1 }
`})

	expect(t, effectsOf(t, p, "Assigned"), "WRITE parameter[0].N ?", "WRITE unknown object... ?")
	expect(t, effectsOf(t, p, "Kept"), "WRITE parameter[0].N")
}

func TestSummary_ACallWithManyTargetsKeepsTheirEffects(t *testing.T) {
	var src strings.Builder

	src.WriteString("package a\n\ntype T struct{ N int }\n\ntype I interface{ Do(t *T) }\n\nfunc Run(i I, t *T) { i.Do(t) }\n")

	for i := range maxTargets + 1 {
		fmt.Fprintf(&src, "\ntype I%d struct{}\n\nfunc (I%d) Do(t *T) { t.N = %d }\n", i, i, i)
	}

	p := load(t, map[string]string{"a/a.go": src.String()})

	expect(t, effectsOf(t, p, "Run"), "READ *parameter[0] ?", "WRITE parameter[1].N ? via a.I0.Do")
}

func TestSummary_ManyEffectsAreTakenTogetherAndNotDropped(t *testing.T) {
	var fields, body strings.Builder

	for i := range 20 {
		fmt.Fprintf(&fields, "\tA%d *In\n", i)

		for j := range 20 {
			fmt.Fprintf(&body, "\to.A%d.B%d = 1\n", i, j)
		}
	}

	for j := range 20 {
		if j == 0 {
			fields.WriteString("}\n\ntype In struct {\n")
		}

		fmt.Fprintf(&fields, "\tB%d int\n", j)
	}

	p := load(t, map[string]string{"a/a.go": "package a\n\ntype Out struct {\n" + fields.String() + "}\n\nfunc Set(o *Out) {\n" + body.String() + "}\n"})
	got := effectsOf(t, p, "Set")

	for _, want := range []string{"WRITE parameter[0].A0.B0", "WRITE parameter[0].A19... ?"} {
		if !slices.Contains(got, want) {
			t.Errorf("no %q in %d effects", want, len(got))
		}
	}
}

func TestSummary_ACollapsedPlaceOnlyGivesValuesOfAFittingType(t *testing.T) {
	p := load(t, map[string]string{"a/a.go": `package a

import "strings"

type N struct {
	Next *N
	Name string
	Kid  *K
}

type K struct{ V int }

func F(n *N, k *K) {
	n.Next.Next.Kid = k
	n.Next.Next.Name = strings.Trim("a", "b")
	n.Next.Next.Next.Kid.V = 1
}
`})

	for _, e := range effectsOf(t, p, "F") {
		if strings.Contains(e, "result of") || strings.Contains(e, "parameter[1].") && !strings.Contains(e, "parameter[1].V") {
			t.Errorf("a value of another type is stepped into: %s", e)
		}
	}
}

const reviewed = `package a

import (
	"encoding/json"
	"fmt"
)

type T struct{ N int; P *T }

type Box struct{ P *T; F func(); S string }

type A struct{ X *T }

type B struct{ X *T }

func one() {}

func Keys(m map[*T]bool) { for k := range m { k.N = 1 } }

func OwnKeys(k *T) { m := map[*T]bool{k: true}; for x := range m { x.N = 1 } }

func GivenKeys(k *T, f func(map[*T]bool)) { f(map[*T]bool{k: true}) }

func Convert(n *T) { a := A{n}; b := B(a); b.X.N = 1 }

func ConvertPointer(a *A) { (*B)(a).X.N = 1 }

func anonymous(x *struct{ X *T }) { x.X.N = 1 }

func Anonymous(n *T) { anonymous(&struct{ X *T }{n}) }

func clear1(b *Box) { b.P = nil }

func Cleared(p *T) *T { h := &Box{P: p}; clear1(h); return h.P }

func reset(b *Box) { *b = Box{} }

func Reset(p *T) *T { h := &Box{P: p}; reset(h); return h.P }

func Default(s string) string { if s == "" { s = "default" }; return s }

func Early(p *T) *T { if p.N > 0 { return nil }; return p }

func Around(p *T) *T { x := p; for x.N > 0 { x.N-- }; return x }

func keep(b *Box, p *T) { b.P = p }

func KeepLocal(p *T) { b := &Box{}; keep(b, p) }

func KeepGiven(b *Box, p *T) { keep(b, p) }

func LocalChannel(p *T) { c := make(chan *T, 1); c <- p; <-c }

func OwnVariable(p *T) { var x *T; func() { x = p }(); _ = x }

func generic[M ~map[K]V, K comparable, V any](m M) { for k := range m { delete(m, k) } }

func Panics(p *T) { panic(p) }

func Unknowns(p *T) { _ = json.Unmarshal(nil, p); fmt.Sscan("", p) }
`

func TestSummary_WritesThroughMapKeysAndConvertedStructs(t *testing.T) {
	p := load(t, map[string]string{"a/a.go": reviewed})

	writes := func(name string) []string {
		return slices.DeleteFunc(effectsOf(t, p, name), func(e string) bool { return !strings.HasPrefix(e, "WRITE") })
	}

	expect(t, writes("Keys"), "WRITE parameter[0][key].N ?")
	expect(t, writes("OwnKeys"), "WRITE parameter[0].N ?")
	expect(t, writes("Convert"), "WRITE parameter[0].N")
	expect(t, writes("ConvertPointer"), "WRITE parameter[0].X.N")
	expect(t, writes("Anonymous"), "WRITE parameter[0].N via a.anonymous")

	unknown := summaryOf(t, p, "GivenKeys").Unknown
	if !slices.ContainsFunc(unknown, func(u UnknownEffect) bool { return u.Target == "parameter[0]" }) {
		t.Errorf("the key is not handed over: %+v", unknown)
	}
}

func TestSummary_ResultsAreCertainOnlyWhenNothingElseIsReturned(t *testing.T) {
	p := load(t, map[string]string{"a/a.go": reviewed})

	for name, want := range map[string]Certainty{"Cleared": Possible, "Reset": Possible, "Default": Possible, "Early": Possible, "Around": Proven} {
		s := summaryOf(t, p, name)
		for _, r := range s.Returns {
			for _, o := range r.Origins {
				if o.Value == "parameter[0]" && o.Certainty != want {
					t.Errorf("%s returns parameter[0] %s, want %s", name, o.Certainty, want)
				}
			}
		}

		if want == Proven && len(s.Returns) == 0 {
			t.Errorf("%s returns nothing", name)
		}
	}
}

func TestSummary_EscapesOnlyByWhatOutlivesTheCall(t *testing.T) {
	p := load(t, map[string]string{"a/a.go": reviewed})

	for name, want := range map[string][]string{
		"KeepLocal": nil, "LocalChannel": nil, "OwnVariable": nil,
		"KeepGiven": {"parameter[1] parameter"}, "Panics": {"parameter[0] panic"},
	} {
		var got []string
		for _, e := range summaryOf(t, p, name).Escapes {
			got = append(got, e.Value+" "+string(e.To))
		}

		if !slices.Equal(got, want) {
			t.Errorf("%s: escapes %v, want %v", name, got, want)
		}
	}
}

func TestSummary_EveryUnknownCalleeOfTheFunctionIsNamed(t *testing.T) {
	p := load(t, map[string]string{"a/a.go": reviewed})

	var got []string
	for _, u := range summaryOf(t, p, "Unknowns").Unknown {
		got = append(got, u.Callee+" "+u.Target)
	}

	expect(t, got, "encoding/json.Unmarshal parameter[0]", "fmt.Sscan parameter[0]")
}
