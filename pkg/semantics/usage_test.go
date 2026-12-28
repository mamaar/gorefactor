package semantics

import (
	"fmt"
	"strings"
	"testing"
)

const depsSource = `package a

type Log struct{ lines []string }

func (l *Log) Add(s string) { l.lines = append(l.lines, s) }

type Deps struct {
	Log   *Log
	Name  string
	Count int
	Extra map[string]int
}

func New() *Deps { d := &Deps{Name: "x"}; d.Count = 1; return d }

func Handle(d *Deps) { d.Log.Add(d.Name); bump(&d.Count) }

func bump(n *int) { *n++ }

func outer(d *Deps) { Handle(d) }

func fill(d *Deps) { d.Extra["a"] = 1 }

func unused(d *Deps) {}

func hidden(d *Deps, f func(*Deps)) { f(d) }
`

func TestFieldUsage_FieldsUsedThroughEachHolder(t *testing.T) {
	p := load(t, map[string]string{"a/a.go": depsSource})

	got, err := p.FieldUsage(t.Context(), FieldQuery{Type: "Deps"})
	if err != nil {
		t.Fatal(err)
	}

	var holders []string

	for _, h := range got.Holders {
		line := fmt.Sprintf("%s %s reads %v writes %v", strings.TrimPrefix(h.Function, mod), h.Parameter, h.Read, h.Written)
		if h.Unknown {
			line += " unknown"
		}

		holders = append(holders, line)
	}

	expect(t, holders,
		"a.Handle parameter[0] reads [Count Log Name] writes [Count]",
		"a.outer parameter[0] reads [Count Log Name] writes [Count]",
		"a.fill parameter[0] reads [Extra] writes []",
		"a.unused parameter[0] reads [] writes []",
		"a.hidden parameter[0] reads [] writes [] unknown",
	)

	if got.Type != mod+"a.Deps" || len(got.Fields) != 4 || got.Fields[0].Name != "Log" || got.Fields[0].Readers != 1 ||
		got.Fields[2] != (FieldCount{Name: "Count", Type: "int", Writers: 1, Addressed: 1}) {
		t.Errorf("got %+v", got)
	}
}

func TestObjectMutations_WhereAnObjectOfATypeIsChanged(t *testing.T) {
	p := load(t, map[string]string{"a/a.go": depsSource})

	for field, want := range map[string][]string{
		"": {
			"write pointer parameter[0].Count at a.bump:18 in a.Handle",
			"write map parameter[0].Extra[*] at a.fill:22 in a.fill",
			"write field allocation of example.com/w/a.Deps at a.go:14.Name at a.New:14 in a.New fresh",
			"write field allocation of example.com/w/a.Deps at a.go:14.Count at a.New:14 in a.New fresh",
			"write field parameter[0].Log.lines at a.Log.Add:5 in a.Handle",
			"write slice parameter[0].Log.lines[*] at a.Log.Add:5 in a.Handle ?",
		},
		"Extra": {"write map parameter[0].Extra[*] at a.fill:22 in a.fill"},
	} {
		got, err := p.ObjectMutations(t.Context(), FieldQuery{Type: "Deps", Field: field})
		if err != nil {
			t.Fatal(err)
		}

		var lines []string

		for _, m := range got.Mutations {
			at := m.Function
			if len(m.Chain) > 0 {
				at = m.Chain[len(m.Chain)-1].Callee
			}

			line := fmt.Sprintf("%s %s %s at %s:%d in %s", m.Op, m.Kind, m.Target, strings.TrimPrefix(at, mod), m.Line, strings.TrimPrefix(m.Function, mod))
			if m.Fresh {
				line += " fresh"
			}

			if m.Certainty == Possible {
				line += " ?"
			}

			lines = append(lines, line)
		}

		expect(t, lines, want...)
	}
}

func TestFieldQueries_RejectWhatIsNotAStruct(t *testing.T) {
	p := load(t, map[string]string{
		"a/a.go": "package a\n\ntype T struct{ N int }\n\ntype M map[string]int\n",
		"b/b.go": "package b\n\ntype T struct{ N int }\n",
	})

	for q, want := range map[FieldQuery]string{
		{Type: "T"}: "ambiguous", {Type: "Nope"}: "not found", {Type: "M"}: "not a struct",
		{Type: "T", Package: mod + "a", Field: "X"}: "no field X",
	} {
		_, err := p.ObjectMutations(t.Context(), q)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%+v: error %v, want one naming %q", q, err, want)
		}
	}
}

func TestSharedState_GlobalsGoroutinesAndHolders(t *testing.T) {
	p := load(t, map[string]string{"a/a.go": `package a

import "sync"

var hits int

var table = map[string]int{"a": 1}

const limit = 3

var fixed = []int{limit}

func Hit() { hits++; table["b"] = fixed[0] }

func Hits() int { return hits }

type DB struct{ n int }

func (d *DB) Inc() { d.n++ }

func (d *DB) N() int { return d.n }

type W struct{ db *DB }

func (w *W) Do() { w.db.Inc() }

type R struct{ db *DB }

func (r *R) Do() int { return r.db.N() }

func NewW(d *DB) *W { return &W{db: d} }

func Wire() (*W, *R) { d := &DB{}; return NewW(d), &R{db: d} }

func Apart() (*W, *W) { return NewW(&DB{}), NewW(&DB{}) }

func Race() int {
	d := &DB{}
	d.n = 1
	go d.Inc()
	return d.n
}

func ReadOnly(d *DB) int {
	go d.N()
	return d.n
}

func Loop(d *DB) {
	var wg sync.WaitGroup
	for range 3 {
		go d.Inc()
	}
	wg.Wait()
}

func Own() { for range 3 { d := &DB{}; go d.Inc() } }
`})

	got, err := p.SharedState(t.Context(), SharedQuery{})
	if err != nil {
		t.Fatal(err)
	}

	sites := func(all []SharedAccess) string {
		var out []string

		for _, a := range all {
			line := fmt.Sprintf("%s:%s:%d", a.Op, strings.TrimPrefix(a.Function, mod), a.Line)
			if a.Concurrent {
				line += " go"
			}

			out = append(out, line)
		}

		return strings.Join(out, ", ")
	}

	var globals, objects, holders []string
	for _, g := range got.Globals {
		globals = append(globals, strings.TrimPrefix(g.Name, mod)+" <- "+sites(g.Accesses))
	}

	for _, o := range got.Goroutines {
		objects = append(objects, strings.TrimPrefix(o.Function, mod)+" "+o.Object+" <- "+sites(o.Accesses))
	}

	for _, h := range got.Held {
		line := strings.TrimPrefix(h.Function, mod) + " " + h.Object + " in"
		for _, x := range h.Holders {
			line += " " + x.Field
		}

		for _, m := range h.Mutations {
			line += " <- " + strings.TrimPrefix(m.Function, mod)
		}

		holders = append(holders, line)
	}

	expect(t, globals,
		"a.hits <- read:a.Hit:13, write:a.Hit:13, read:a.Hits:15",
		"a.table <- read:a.Hit:13, write:a.Hit:13",
	)
	expect(t, objects,
		"a.Race allocation of example.com/w/a.DB at a.go:38.n <- read:a.DB.Inc:19 go, write:a.DB.Inc:19 go, read:a.Race:41",
		"a.Loop parameter[0].n <- read:a.DB.Inc:19 go, write:a.DB.Inc:19 go",
	)
	expect(t, holders, "a.Wire allocation of example.com/w/a.DB at a.go:33 in example.com/w/a.R.db example.com/w/a.W.db <- a.W.Do")
}

func TestObjectMutations_OverwritingAWholeObject(t *testing.T) {
	p := load(t, map[string]string{"a/a.go": `package a

type Inv struct{ N int }

func Reset(i *Inv) { *i = Inv{} }

func First(i []Inv) { i[0] = Inv{} }

func Copy(i Inv) Inv { j := i; return j }
`})

	got, err := p.ObjectMutations(t.Context(), FieldQuery{Type: "Inv", Field: "N"})
	if err != nil {
		t.Fatal(err)
	}

	var lines []string
	for _, m := range got.Mutations {
		lines = append(lines, strings.TrimPrefix(m.Function, mod)+" "+m.Target)
	}

	expect(t, lines, "a.First parameter[0][*]", "a.Reset *parameter[0]")
}

func TestFieldUsage_CopiesAndOverwrites(t *testing.T) {
	p := load(t, map[string]string{"a/a.go": `package a

import (
	"encoding/json"
	"fmt"
)

type Cfg struct{ A int; B string }

func Marshal(c *Cfg) { json.Marshal(*c) }

func Print(c Cfg) { fmt.Println(c) }

func through(c *Cfg) { Print(*c) }

func Reset(c *Cfg) { *c = Cfg{} }

func Name(c Cfg) string { return c.B }
`})

	got, err := p.FieldUsage(t.Context(), FieldQuery{Type: "Cfg"})
	if err != nil {
		t.Fatal(err)
	}

	var lines []string
	for _, h := range got.Holders {
		lines = append(lines, fmt.Sprint(strings.TrimPrefix(h.Function, mod), h.Read, h.Written, h.Unknown))
	}

	expect(t, lines, "a.Marshal[] [] true", "a.Print[] [] true", "a.through[] [] true", "a.Reset[] [A B] false", "a.Name[B] [] false")
}

func TestSharedState_InitializationIsNoSharing(t *testing.T) {
	p := load(t, map[string]string{"a/a.go": `package a

var table map[string]int

var later int

func init() { table = map[string]int{}; fill() }

func fill() { table["x"] = 1; later = 1 }

func R() int { return table["x"] + later }

func Set() { later = 2 }
`})

	got, err := p.SharedState(t.Context(), SharedQuery{})
	if err != nil {
		t.Fatal(err)
	}

	if len(got.Globals) != 1 || got.Globals[0].Name != mod+"a.later" || len(got.Globals[0].Accesses) != 2 {
		t.Errorf("got %+v", got.Globals)
	}
}

func TestSharedState_WaysToShareWithAGoroutine(t *testing.T) {
	src := `package a

import "sync"

type Inv struct{ N int; In struct{ M int } }

func (i *Inv) Inc() { i.N++ }

func start(i *Inv) { go i.Inc() }

func Group(i *Inv) { var wg sync.WaitGroup; wg.Go(func() { i.N++ }); i.N++ }

func Callee(i *Inv) { start(i); i.N++ }

func Whole(i *Inv) Inv { go i.Inc(); return *i }

func Overwrite(i *Inv) { go i.Inc(); *i = Inv{} }

func Deferred(i *Inv) { defer i.Inc(); go i.Inc() }

func Other(i *Inv) int { go i.Inc(); return i.In.M }

func Before(i *Inv) { i.N++; go i.Inc() }

func parallel(i *Inv) { var wg sync.WaitGroup; wg.Go(i.Inc); wg.Wait() }

func Waited(i *Inv) { parallel(i); i.N++ }
`
	for _, withTest := range []bool{false, true} {
		files := map[string]string{"a/a.go": src}
		if withTest {
			files["a/a_test.go"] = "package a\n"
		}

		got, err := program(t, loadView(t, files), withTest).SharedState(t.Context(), SharedQuery{})
		if err != nil {
			t.Fatal(err)
		}

		var fns []string
		for _, o := range got.Goroutines {
			fns = append(fns, strings.TrimPrefix(o.Function, mod))
		}

		expect(t, fns, "a.Group", "a.Callee", "a.Whole", "a.Overwrite", "a.Deferred")
	}
}
