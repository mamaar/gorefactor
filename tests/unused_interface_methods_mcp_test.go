package tests_test

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/mamaar/gorefactor/tests/mcptest"
)

const uimOps = `package main

type Op interface {
	Type() string
	Describe() string
	Run()
}

type add struct{}

func (add) Type() string     { return "add" }
func (add) Describe() string { return "adds" }
func (add) Run()             {}

func New() Op { return add{} }

func main() { New().Run() }
`

// uimReported returns the unused symbols as file:name.
func uimReported(t *testing.T, args map[string]any, files map[string]string) []string {
	t.Helper()

	out, _ := callUnused(t, args, files)

	return declarations(out.Unused)
}

func TestUnused_InterfaceMethodNothingLiveCallsIsReported(t *testing.T) {
	out, _ := callUnused(t, map[string]any{"include_exported": true}, map[string]string{
		"p/p.go":      uimOps,
		"p/p_test.go": "package main\n\nimport \"testing\"\n\nfunc TestType(t *testing.T) { _ = New().Type() }\n",
	})

	if got := declarations(out.Unused); !reflect.DeepEqual(got, []string{"p.go:Describe", "p.go:Type"}) {
		t.Fatalf("unused = %v, want Describe and Type: the implementations stay judged as before", got)
	}

	for _, it := range out.Unused {
		want := map[string]string{"Type": "Only referenced from tests", "Describe": "No references found"}[it.Name]
		if !strings.HasPrefix(it.Reason, want) || !strings.Contains(it.Reason, "safe_delete removes it from the interface") {
			t.Errorf("%s reason = %q, want %q and the safe_delete hint", it.Name, it.Reason, want)
		}

		if it.SafeToDelete {
			t.Errorf("%s is exported and must not be safe to delete", it.Name)
		}
	}
}

func TestUnused_InterfaceMethodsOtherPackagesNeedThroughTheirOwnInterfacesStay(t *testing.T) {
	out, _ := callUnused(t, map[string]any{"include_exported": true}, map[string]string{
		"p/p.go": `package p

type Op interface {
	A() int
	B() int
	C() int
	D() int
	Run()
}

type impl struct{}

func (impl) A() int { return 0 }
func (impl) B() int { return 0 }
func (impl) C() int { return 0 }
func (impl) D() int { return 0 }
func (impl) Run()   {}

func New() Op { return impl{} }
`,
		"q/q.go": "package q\n\ntype needsB interface{ B() int }\n\nfunc UseB(x needsB) int { return x.B() }\n",
		"r/r.go": "package r\n\ntype needsD interface{ D() int }\n\nfunc UseD(x needsD) int { return x.D() }\n",
		"main.go": `package main

import (
	"example.com/threadmcp/p"
	"example.com/threadmcp/q"
	"example.com/threadmcp/r"
)

func main() {
	o := p.New()
	o.Run()
	_ = q.UseB(o) + r.UseD(o)
}
`,
	})

	if got := declarations(out.Unused); !reflect.DeepEqual(got, []string{"p.go:A", "p.go:C"}) {
		t.Fatalf("unused = %v, want A and C: q and r need B and D", got)
	}
}

func TestUnused_InterfaceMethodsFollowTheExportRuleOfTheirInterface(t *testing.T) {
	for _, tc := range []struct {
		name, iface, method string
		includeExported     bool
		want                []string
	}{
		{"exported both, default", "Store", "Save", false, []string{}},
		{"exported both, include_exported", "Store", "Save", true, []string{"p.go:Save"}},
		{"unexported interface", "store", "Save", false, []string{"p.go:Save"}},
		{"unexported method", "Store", "save", false, []string{"p.go:save"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, _ := callUnused(t, map[string]any{"include_exported": tc.includeExported}, map[string]string{
				"p/p.go": "package main\n\ntype " + tc.iface + " interface{ " + tc.method + "() }\n\nfunc main() { var x " + tc.iface + "; _ = x }\n",
			})

			if got := declarations(out.Unused); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("unused = %v, want %v", got, tc.want)
			}

			for _, it := range out.Unused {
				if it.SafeToDelete != (tc.iface == "store" || tc.method == "save") {
					t.Errorf("%s safe_to_delete = %v", it.Name, it.SafeToDelete)
				}
			}
		})
	}
}

func TestUnused_InterfaceMethodStaysWhenLiveCodeReachesIt(t *testing.T) {
	const decls = `package main

type A interface{ M() int }

type B interface {
	A
	N() int
}

type impl struct{}

func (impl) M() int { return 0 }
func (impl) N() int { return 0 }

func New() B { return impl{} }
`

	for name, use := range map[string]string{
		"call through the interface":          "func main() { _, _ = New().M(), New().N() }",
		"call through an embedding interface": "func main() { var b B = New(); _, _ = b.M(), b.N() }",
		"method value":                        "func main() { f := New().M; _, _ = f(), New().N() }",
		"type parameter constrained by it":    "func call[T A](x T) int { return x.M() }\n\nfunc main() { _, _ = call(New()), New().N() }",
	} {
		t.Run(name, func(t *testing.T) {
			got := uimReported(t, map[string]any{"include_exported": true}, map[string]string{"p/p.go": decls + "\n" + use + "\n"})
			if !reflect.DeepEqual(got, []string{}) {
				t.Errorf("unused = %v, want nothing", got)
			}
		})
	}
}

func TestUnused_InterfaceMethodOnlyUnusedCodeCallsIsReported(t *testing.T) {
	out, _ := callUnused(t, map[string]any{"include_exported": true}, map[string]string{
		"p/p.go": "package main\n\ntype A interface{ M() int }\n\ntype impl struct{}\n\nfunc (impl) M() int { return 0 }\n\nfunc New() A { return impl{} }\n\nfunc dead(a A) int { return a.M() }\n\nfunc main() { _ = New() }\n",
	})

	if got := declarations(out.Unused); !reflect.DeepEqual(got, []string{"p.go:M", "p.go:dead"}) {
		t.Fatalf("unused = %v, want M and dead", got)
	}

	for _, it := range out.Unused {
		if it.Name == "M" && !strings.HasPrefix(it.Reason, "Only referenced from unused code") {
			t.Errorf("M reason = %q", it.Reason)
		}
	}
}

func TestUnused_InterfaceMethodStaysWhereTheValueChangesInterface(t *testing.T) {
	const decls = `package main

type A interface{ M() int }

type Y interface{ M() int }

type impl struct{}

func (impl) M() int { return 0 }

func useY(y Y) int { return y.M() }

var _ = useY

func NewA() A { return impl{} }
`

	for name, tc := range map[string]struct {
		use  string
		want []string
	}{
		"converted to an interface declaring it": {"func toY(a A) Y { return a }\n\nfunc main() { _ = useY(toY(NewA())) }", []string{}},
		"same interface passed on":               {"func same(a A) A { return a }\n\nfunc main() { same(NewA()) }", []string{"p.go:M"}},
		"type assertion to the interface":        {"func main() { var v any = NewA(); _, _ = v.(A) }", []string{}},
		"type switch case":                       {"func main() {\n\tswitch NewA().(type) {\n\tcase A:\n\t}\n}", []string{}},
		"assertion to an embedding interface":    {"type E interface {\n\tA\n\tZ() int\n}\n\nfunc main() { _, _ = NewA().(E) }", []string{}},
	} {
		t.Run(name, func(t *testing.T) {
			got := uimReported(t, map[string]any{"include_exported": true}, map[string]string{"p/p.go": decls + "\n" + tc.use + "\n"})
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("unused = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestUnused_InterfaceMethodMarkerStaysWhileImplementationsAreEmpty(t *testing.T) {
	const decls = `package main

type Tag interface{ isTag() }

type one struct{}

func (one) isTag() {}

type two struct{}

func (*two) isTag() %s

func main() { var _ Tag = one{}; var _ Tag = &two{} }
`

	for name, tc := range map[string]struct {
		body string
		want []string
	}{
		"all empty":        {"{}", []string{}},
		"one has a body":   {"{ println() }", []string{"p.go:isTag"}},
		"one only comment": {"{ /* tag */ }", []string{}},
	} {
		t.Run(name, func(t *testing.T) {
			got := uimReported(t, nil, map[string]string{"p/p.go": strings.Replace(decls, "%s", tc.body, 1)})
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("unused = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestUnused_MethodsOfAnUnusedInterfaceAreNotReportedApart(t *testing.T) {
	got := uimReported(t, nil, map[string]string{"p/p.go": "package main\n\ntype gone interface{ Do() }\n\nfunc main() {}\n"})
	if !reflect.DeepEqual(got, []string{"p.go:gone"}) {
		t.Errorf("unused = %v, want only gone", got)
	}
}

func TestUnused_InterfaceMethodReportRespectsPackageFilter(t *testing.T) {
	files := map[string]string{
		"p/p.go": "package p\n\ntype store interface{ Save() }\n\nvar v store\n\nfunc init() { _ = v }\n",
		"q/q.go": "package q\n\ntype store interface{ Load() }\n\nvar v store\n\nfunc init() { _ = v }\n",
	}

	if got := uimReported(t, map[string]any{"package": "q"}, files); !reflect.DeepEqual(got, []string{"q.go:Load"}) {
		t.Errorf("unused = %v, want only q's Load", got)
	}
}

func TestUnused_SafeInterfaceMethodCanBeDeletedWithSafeDelete(t *testing.T) {
	files := map[string]string{"p/p.go": "package main\n\ntype store interface {\n\tSave() int\n\tLoad() int\n}\n\ntype disk struct{}\n\nfunc (disk) Save() int { return 0 }\nfunc (disk) Load() int { return 0 }\n\nfunc main() { var s store = disk{}; _ = s.Load() }\n"}

	dir := writeInlineWorkspace(t, files)
	goVets(t, dir, "")

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	unused := callJSON(t, sess, "unused", map[string]any{})
	items := unused["unused_symbols"].([]any)

	if len(items) != 1 || items[0].(map[string]any)["name"] != "Save" || items[0].(map[string]any)["safe_to_delete"] != true {
		t.Fatalf("unused = %v, want Save, safe to delete", items)
	}

	r, text := sdCall(t, sess, "safe_delete", map[string]any{"symbol": "store.Save", "source_file": "p/p.go"})
	if r.IsError {
		t.Fatalf("safe_delete refused what unused called safe: %s", text)
	}

	goVets(t, dir, "")
}

func TestLint_UnusedExportNamesInterfaceMethodAndPropagate(t *testing.T) {
	dir := writeInlineWorkspace(t, map[string]string{
		"go.mod": "module example.com/lint\n\ngo 1.22\n",
		"a/a.go": "package a\n\ntype Store interface{ Save() int }\n\ntype disk struct{}\n\nfunc (disk) Save() int { return 0 }\n\nfunc New() Store { return disk{} }\n",
		"b/b.go": "package main\n\nimport \"example.com/lint/a\"\n\nfunc main() { _ = a.New() }\n",
	})

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	_, text := sdCall(t, sess, "lint", map[string]any{"analyzers": []string{"unusedexport"}})
	for _, want := range []string{"Store.Save", "safe_delete", "propagate"} {
		if !strings.Contains(text, want) {
			t.Errorf("lint output lacks %q:\n%s", want, text)
		}
	}
}

// uimFinding returns the finding for the interface method name, nil when it is
// not reported, and whether an unforced safe_delete of iface.name is accepted
// as a dry run.
func uimFinding(t *testing.T, files map[string]string, args map[string]any, iface, name, file string) (finding map[string]any, accepted bool) {
	t.Helper()

	dir := writeInlineWorkspace(t, files)
	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)

	defer sess.Close()

	if args == nil {
		args = map[string]any{}
	}

	first, last := interfaceLines(files[file], iface)

	items, _ := callJSON(t, sess, "unused", args)["unused_symbols"].([]any)
	for _, it := range items {
		m := it.(map[string]any)
		line := int(m["line"].(float64))

		if m["name"] == name && line >= first && line <= last {
			finding = m
		}
	}

	r, text := sdCall(t, sess, "safe_delete", map[string]any{"symbol": iface + "." + name, "source_file": file, "dry_run": true})

	return finding, !r.IsError && !strings.Contains(text, "blocking_issue")
}

// interfaceLines returns the first and last line of the declaration of the
// interface type iface in src.
func interfaceLines(src, iface string) (first, last int) {
	lines := strings.Split(src, "\n")
	for i, l := range lines {
		if !strings.HasPrefix(l, "type "+iface+" interface") {
			continue
		}

		first, last = i+1, i+1

		for k := i + 1; !strings.HasSuffix(l, "}") && k < len(lines); k++ {
			if lines[k] == "}" {
				last = k + 1
				break
			}
		}

		return first, last
	}

	return 0, 0
}

const uimBase = `package main

type a interface {
	M() int
	Keep()
}

type y interface{ M() int }

type impl struct{}

func (impl) M() int { return 0 }
func (impl) Keep()  {}

func mk() a { return impl{} }

func useY(v y) int { return v.M() }

var other y

%s

func main() {
	mk().Keep()
	%s
}
`

// A method the type check of the workspace without it needs is used, whatever
// conversion records say; safe_to_delete is true only when safe_delete accepts.
func TestUnused_InterfaceMethodTheTypeCheckNeedsIsNotReportedAndSafeToDeleteMatchesSafeDelete(t *testing.T) {
	for name, tc := range map[string]struct {
		decls, body string
		reported    bool
		reasonStart string
		extra       map[string]string
		safe        bool
	}{
		"converted to y":                     {body: "useY(mk())"},
		"struct embedding the interface":     {decls: "type s struct{ a }", body: "useY(s{mk()})"},
		"pointer to such a struct":           {decls: "type s struct{ a }", body: "useY(&s{})"},
		"type argument of a constraint":      {decls: "type box[T y] struct{}", body: "_ = box[a]{}"},
		"instantiated function value":        {decls: "func g[T y]() {}", body: "f := g[a]\n\tf()"},
		"inferred type argument":             {decls: "func gs[T y](xs []T) {}", body: "gs([]a{mk()})"},
		"comparison with a y":                {body: "_ = mk() == other"},
		"switch on it with a y case":         {body: "switch mk() {\n\tcase other:\n\t}"},
		"range assigning to a y":             {body: "var v y\n\tfor _, v = range []a{mk()} {\n\t\t_ = v\n\t}\n\t_ = v"},
		"iterator range assigning to a y":    {body: "var v y\n\tfor v = range func(yield func(a) bool) { yield(mk()) } {\n\t\t_ = v\n\t}\n\t_ = v", extra: map[string]string{"go.mod": "module example.com/threadmcp\n\ngo 1.23\n"}},
		"nothing uses it":                    {reported: true, reasonStart: "No references found", safe: true},
		"converted in unused code":           {decls: "func dead() y { return mk() }", reported: true, reasonStart: "Only referenced from unused code"},
		"converted in a test of the package": {reported: true, reasonStart: "Only referenced from tests", extra: map[string]string{"p/p_test.go": "package main\n\nimport \"testing\"\n\nfunc TestY(t *testing.T) { useY(mk()) }\n"}},
	} {
		t.Run(name, func(t *testing.T) {
			files := map[string]string{"p/p.go": fmt.Sprintf(uimBase, tc.decls, tc.body)}
			maps.Copy(files, tc.extra)

			finding, accepted := uimFinding(t, files, nil, "a", "M", "p/p.go")

			switch {
			case tc.reported && finding == nil:
				t.Fatal("M is not reported")
			case !tc.reported && finding != nil:
				t.Fatalf("M is reported: %v", finding)
			case tc.reported && !strings.HasPrefix(finding["reason"].(string), tc.reasonStart):
				t.Errorf("reason = %q, want prefix %q", finding["reason"], tc.reasonStart)
			}

			if finding != nil && finding["safe_to_delete"] != tc.safe {
				t.Errorf("safe_to_delete = %v, want %v", finding["safe_to_delete"], tc.safe)
			}

			if finding != nil && finding["safe_to_delete"] == true && !accepted {
				t.Error("safe_to_delete is true but safe_delete refuses")
			}

			if finding == nil && accepted {
				t.Error("M is not reported but safe_delete accepts it")
			}
		})
	}
}

func TestUnused_InterfaceMethodOnlyAnotherPackagesTestNeedsIsReportedAsOnlyTests(t *testing.T) {
	finding, _ := uimFinding(t, map[string]string{
		"go.mod":          "module example.com/ot\n\ngo 1.22\n",
		"lib/lib.go":      "package lib\n\ntype a interface {\n\tM() int\n\tKeep()\n}\n\ntype impl struct{}\n\nfunc (impl) M() int { return 0 }\nfunc (impl) Keep()  {}\n\nfunc Mk() a { return impl{} }\n",
		"main.go":         "package main\n\nimport \"example.com/ot/lib\"\n\nfunc main() { lib.Mk().Keep() }\n",
		"lib/lib_test.go": "package lib_test\n\nimport (\n\t\"testing\"\n\n\t\"example.com/ot/lib\"\n)\n\ntype y interface{ M() int }\n\nfunc TestY(t *testing.T) { var _ y = lib.Mk() }\n",
	}, map[string]any{"include_exported": true}, "a", "M", "lib/lib.go")

	if finding == nil || !strings.HasPrefix(finding["reason"].(string), "Only referenced from tests") || finding["safe_to_delete"] != false {
		t.Errorf("finding = %v, want only tests, not safe", finding)
	}
}

func TestUnused_InterfaceMethodAMarkedTestKeeps(t *testing.T) {
	files := map[string]string{
		"go.mod":       "module example.com/rm\n\ngo 1.22\n",
		"skip/skip.go": "package skip\n\nimport \"testing\"\n\nfunc ManualTool(t *testing.T) {}\n",
		"p/p.go":       fmt.Sprintf(uimBase, "", ""),
		"p/p_test.go":  "package main\n\nimport (\n\t\"testing\"\n\n\t\"example.com/rm/skip\"\n)\n\nfunc TestY(t *testing.T) { skip.ManualTool(t); useY(mk()) }\n",
	}

	if finding, _ := uimFinding(t, files, nil, "a", "M", "p/p.go"); finding == nil {
		t.Fatal("without root_markers M is only used by a test")
	}

	if finding, _ := uimFinding(t, files, map[string]any{"root_markers": []string{"example.com/rm/skip.ManualTool"}}, "a", "M", "p/p.go"); finding != nil {
		t.Errorf("a test that calls a root marker keeps M, got %v", finding)
	}
}

func TestUnused_InterfaceMethodMarkerHeldByAnEmbeddedBase(t *testing.T) {
	const src = `package main

type node interface {
	Pos() int
	isNode()
}

type base struct{}

func (base) isNode() %s

type id struct{ %s }

func (id) Pos() int { return 0 }

func main() {
	var n node = id{}
	_ = n.Pos()
}
`

	for name, tc := range map[string]struct {
		body, embed string
		reported    bool
	}{
		"embedded value, empty":    {"{}", "base", false},
		"embedded pointer":         {"{}", "*base", false},
		"embedded, with a body":    {"{ println() }", "base", true},
		"embedded pointer, a body": {"{ println() }", "*base", true},
	} {
		t.Run(name, func(t *testing.T) {
			src := fmt.Sprintf(src, tc.body, tc.embed)
			if tc.embed == "*base" {
				src = strings.Replace(src, "id{}", "id{&base{}}", 1)
			}

			finding, _ := uimFinding(t, map[string]string{"p/p.go": src}, nil, "node", "isNode", "p/p.go")
			if (finding != nil) != tc.reported {
				t.Errorf("isNode finding = %v, want reported %v", finding, tc.reported)
			}
		})
	}
}

// An unrelated generic type with an empty Stop does not decide svc.Stop, in
// whatever order the files come.
func TestUnused_InterfaceMethodMarkerIgnoresGenericTypesThatCannotImplement(t *testing.T) {
	const (
		timer = "package main\n\ntype timer[T any] struct{}\n\nfunc (timer[T]) Stop(n T) {}\n\nvar _ = timer[int]{}\n"
		svc   = "package main\n\ntype svc interface{ Stop() }\n\ntype real struct{ done bool }\n\nfunc (r *real) Stop() { r.done = true }\n\nfunc main() { var s svc = &real{}; _ = s }\n"
	)

	for name, tc := range map[string]struct {
		files   map[string]string
		svcFile string
	}{
		"generic first": {map[string]string{"p/a.go": timer, "p/b.go": svc}, "p/b.go"},
		"generic last":  {map[string]string{"p/a.go": svc, "p/b.go": timer}, "p/a.go"},
	} {
		t.Run(name, func(t *testing.T) {
			finding, _ := uimFinding(t, tc.files, nil, "svc", "Stop", tc.svcFile)
			if finding == nil {
				t.Error("svc.Stop is not reported: a type that cannot implement it hides it")
			}
		})
	}
}

func TestUnused_InterfaceMethodOfEmbeddedInterfaceFollowsTheExportRuleOfEveryEmbedder(t *testing.T) {
	files := map[string]string{
		"go.mod":  "module example.com/emb\n\ngo 1.22\n",
		"p/p.go":  "package p\n\ntype closer interface{ Shut() error }\n\n// Wide embeds closer.\ntype Wide interface{ closer }\n\ntype impl struct{}\n\nfunc (impl) Shut() error { return nil }\n\nfunc Mk() Wide { return impl{} }\n",
		"main.go": "package main\n\nimport \"example.com/emb/p\"\n\nfunc main() { _ = p.Mk() }\n",
	}

	for name, tc := range map[string]struct {
		args     map[string]any
		reported bool
	}{
		"default":                        {nil, false},
		"include_exported":               {map[string]any{"include_exported": true}, true},
		"include_exported, root package": {map[string]any{"include_exported": true, "root_packages": []string{"example.com/emb/p"}}, false},
	} {
		t.Run(name, func(t *testing.T) {
			finding, _ := uimFinding(t, files, tc.args, "closer", "Shut", "p/p.go")
			if (finding != nil) != tc.reported {
				t.Errorf("closer.Shut finding = %v, want reported %v", finding, tc.reported)
			}
		})
	}
}

func TestUnused_InterfaceMethodHintSaysWhatSafeDeleteAndPropagateRemove(t *testing.T) {
	finding, _ := uimFinding(t, map[string]string{"p/p.go": fmt.Sprintf(uimBase, "", "")}, nil, "a", "M", "p/p.go")
	if finding == nil {
		t.Fatal("M is not reported")
	}

	reason := finding["reason"].(string)
	for _, want := range []string{"safe_delete removes it from the interface", "propagate", "implementations"} {
		if !strings.Contains(reason, want) {
			t.Errorf("reason %q lacks %q", reason, want)
		}
	}
}

func TestLint_UnusedExportNamesSafeDeleteForInterfaceMethodWhateverTheCause(t *testing.T) {
	dir := writeInlineWorkspace(t, map[string]string{
		"go.mod":      "module example.com/lint\n\ngo 1.22\n",
		"a/a.go":      "package a\n\ntype Store interface {\n\tSave() int\n\tLoad() int\n}\n\ntype disk struct{}\n\nfunc (disk) Save() int { return 0 }\nfunc (disk) Load() int { return 0 }\n\nfunc New() Store { return disk{} }\n\nfunc dead(s Store) int { return s.Load() }\n",
		"a/a_test.go": "package a\n\nimport \"testing\"\n\nfunc TestSave(t *testing.T) { _ = New().Save() }\n",
		"b/b.go":      "package main\n\nimport \"example.com/lint/a\"\n\nfunc main() { _ = a.New() }\n",
	})

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	_, text := sdCall(t, sess, "lint", map[string]any{"analyzers": []string{"unusedexport"}})
	for _, method := range []string{"Store.Save", "Store.Load"} {
		_, after, _ := strings.Cut(text, method)

		line, _, _ := strings.Cut(after, "\n")
		if !strings.Contains(line, "safe_delete") {
			t.Errorf("%s: finding does not name safe_delete: %s", method, line)
		}
	}
}

const uimDynamic = `package main

import (
%s
)

type shape interface {
	%s
	Keep()
}

type impl struct{}

func (impl) %s
func (impl) Keep() {}

func mk() shape { return impl{} }

type wrap struct {
	shape
	n int
}

%s

func main() {
	mk().Keep()
	%s
}
`

// A method that live code reaches through a value that is not statically the
// interface (a struct embedding it, handed to any or to an outside interface)
// is used for unused as for safe_delete: both judge it by the same uses.
func TestUnused_InterfaceMethodReachedDynamicallyIsNotReportedAndAgreesWithSafeDelete(t *testing.T) {
	for name, tc := range map[string]struct {
		imports, method, impl, decls, body string
		reported                           bool
	}{
		"struct embedding it reaches any":    {imports: `"fmt"`, method: "String() string", impl: `String() string { return "" }`, body: "fmt.Println(wrap{mk(), 1})"},
		"pointer to such a struct":           {imports: `"fmt"`, method: "String() string", impl: `String() string { return "" }`, body: "fmt.Println(&wrap{mk(), 1})"},
		"embedded two levels deep":           {imports: `"fmt"`, method: "String() string", impl: `String() string { return "" }`, decls: "type inner struct{ shape }\n\ntype outer struct{ inner }", body: "fmt.Println(outer{inner{mk()}})"},
		"MarshalJSON through json.Marshal":   {imports: `"encoding/json"`, method: "MarshalJSON() ([]byte, error)", impl: `MarshalJSON() ([]byte, error) { return nil, nil }`, body: "_, _ = json.Marshal(wrap{mk(), 1})"},
		"Unwrap through errors.Is":           {imports: "\"errors\"\n\t\"io\"", method: "Unwrap() error", impl: `Unwrap() error { return nil }`, decls: "type wrapErr struct{ shape }\n\nfunc (wrapErr) Error() string { return \"\" }", body: "_ = errors.Is(wrapErr{mk()}, io.EOF)"},
		"Flush asserted to http.Flusher":     {imports: `"net/http"`, method: "Flush()", impl: `Flush() {}`, body: "var w any = wrap{mk(), 1}\n\t_, _ = w.(http.Flusher)"},
		"selected by a template string":      {imports: "\"os\"\n\t\"text/template\"", method: "Title() string", impl: `Title() string { return "" }`, body: "_ = template.Must(template.New(\"t\").Parse(\"{{.Title}}\")).Execute(os.Stdout, wrap{mk(), 1})"},
		"embedding struct never leaves":      {method: "String() string", impl: `String() string { return "" }`, body: "_ = wrap{mk(), 1}", reported: true},
		"nothing builds an embedding struct": {method: "String() string", impl: `String() string { return "" }`, reported: true},
	} {
		t.Run(name, func(t *testing.T) {
			src := fmt.Sprintf(uimDynamic, tc.imports, tc.method, tc.impl, tc.decls, tc.body)
			method := tc.method[:strings.IndexByte(tc.method, '(')]

			finding, accepted := uimFinding(t, map[string]string{"p/p.go": src}, nil, "shape", method, "p/p.go")

			if (finding != nil) != tc.reported {
				t.Errorf("reported = %v, want %v: %v", finding != nil, tc.reported, finding)
			}

			if accepted != tc.reported {
				t.Errorf("safe_delete accepted = %v, want %v", accepted, tc.reported)
			}
		})
	}
}

const uimAPI = `package main

type closer interface {
	Shut() error
	Keep()
}

type impl struct{}

func (impl) Shut() error { return nil }
func (impl) Keep()       {}

func mk() closer { return impl{} }

%s

func main() {
	mk().Keep()
}
`

// A method with an exported name is part of the exported API when its
// interface is reachable from the type of an exported package-level
// declaration, whatever the interface's own name.
func TestUnused_InterfaceMethodOfAnUnexportedInterfaceTheAPIExposesIsExported(t *testing.T) {
	for name, tc := range map[string]struct {
		decls    string
		exported bool
	}{
		"alias of it":                      {decls: "type Wide = closer", exported: true},
		"defined type from it":             {decls: "type Wide closer", exported: true},
		"exported struct embedding it":     {decls: "type Box struct{ closer }", exported: true},
		"result of an exported function":   {decls: "func Mk() closer { return mk() }", exported: true},
		"parameter of an exported func":    {decls: "func Use(c closer) { c.Keep() }", exported: true},
		"exported variable":                {decls: "var V closer", exported: true},
		"exported field":                   {decls: "type Cfg struct{ C closer }", exported: true},
		"result of an exported method":     {decls: "type S struct{}\n\nfunc (S) Get() closer { return mk() }", exported: true},
		"field of an unexported type":      {decls: "type holder struct{ C closer }\n\nfunc Mk() holder { return holder{} }", exported: true},
		"element of an exported slice":     {decls: "var Vs []closer", exported: true},
		"value of an exported map param":   {decls: "func F(m map[string]closer) {}", exported: true},
		"unexported function":              {decls: "func mk2() closer { return mk() }"},
		"unexported field of exported one": {decls: "type Cfg struct{ c closer }"},
		"unexported variable":              {decls: "var v closer"},
		"nothing mentions it":              {},
	} {
		t.Run(name, func(t *testing.T) {
			files := map[string]string{"p/p.go": fmt.Sprintf(uimAPI, tc.decls)}

			finding, accepted := uimFinding(t, files, nil, "closer", "Shut", "p/p.go")
			if (finding == nil) != tc.exported {
				t.Fatalf("reported without include_exported = %v, want %v: %v", finding != nil, !tc.exported, finding)
			}

			if finding != nil && (finding["safe_to_delete"] != true || !accepted) {
				t.Errorf("an unexported method is safe to delete and safe_delete accepts it: %v accepted=%v", finding, accepted)
			}

			if !tc.exported {
				return
			}

			finding, _ = uimFinding(t, files, map[string]any{"include_exported": true}, "closer", "Shut", "p/p.go")
			if finding == nil || finding["exported"] != true || finding["safe_to_delete"] != false {
				t.Errorf("with include_exported finding = %v, want an exported one that is not safe to delete", finding)
			}
		})
	}
}

// Methods dropped from their interfaces in one check are still judged each by
// itself: those live code needs stay, whatever else is checked with them.
func TestUnused_InterfaceMethodsCheckedTogetherAreJudgedEachOnItsOwn(t *testing.T) {
	const src = `package main

type a interface {
	M() int
	N() int
	Keep()
}

type b interface {
	P() int
	Q() int
	Keep()
}

type s1 interface {
	Stop() int
	Keep()
}

type s2 interface {
	Stop() int
	Keep()
}

type needM interface{ M() int }
type needQ interface{ Q() int }
type needStop interface{ Stop() int }

type impl struct{}

func (impl) M() int { return 0 }
func (impl) N() int { return 0 }
func (impl) P() int { return 0 }
func (impl) Q() int { return 0 }
func (impl) Stop() int { return 0 }
func (impl) Keep()  {}

func useM(v needM) {}
func useQ(v needQ) {}
func useStop(v needStop) {}

func main() {
	var x a = impl{}
	var y b = impl{}
	var z1 s1 = impl{}
	var z2 s2 = impl{}

	x.Keep()
	y.Keep()
	z1.Keep()
	z2.Keep()
	useM(x)
	useQ(y)
	useStop(z2)
}
`

	var got []string

	for _, it := range uimUnusedMethods(t, map[string]string{"p/p.go": src}) {
		line := int(it["line"].(float64))

		for _, iface := range []string{"a", "b", "s1", "s2", "needM", "needQ", "needStop"} {
			first, last := interfaceLines(src, iface)
			if line >= first && line <= last {
				got = append(got, iface+"."+it["name"].(string))
			}
		}
	}

	slices.Sort(got)

	want := []string{"a.N", "b.P", "needM.M", "needQ.Q", "needStop.Stop", "s1.Stop"}
	if !slices.Equal(got, want) {
		t.Errorf("reported interface methods = %v, want %v", got, want)
	}
}

func uimUnusedMethods(t *testing.T, files map[string]string) []map[string]any {
	t.Helper()

	dir := writeInlineWorkspace(t, files)
	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)

	defer sess.Close()

	var out []map[string]any

	items, _ := callJSON(t, sess, "unused", nil)["unused_symbols"].([]any)
	for _, it := range items {
		m := it.(map[string]any)
		if m["kind"] == "Method" {
			out = append(out, m)
		}
	}

	return out
}

// A constraint that names itself (type Ord[T Ord[T]]) reaches itself again
// through its type parameter; the walk ends and the method counts as exposed.
func TestUnused_InterfaceMethodOfASelfReferringConstraintIsExported(t *testing.T) {
	const src = `package p

type Ord[T Ord[T]] interface {
	Less(T) bool
	Unused()
}

func Sort[T Ord[T]](xs []T) {
	for _, x := range xs {
		_ = x.Less(x)
	}
}
`

	got, _ := callUnused(t, nil, map[string]string{"p/p.go": src})
	for _, it := range got.Unused {
		if it.Name == "Unused" {
			t.Errorf("Unused reported: %s", it.Reason)
		}
	}
}

// The error of one removed method hides another's in the same expression, so a
// method used only behind another one is still seen as used.
func TestUnused_InterfaceMethodUsedBehindAnotherDroppedMethodIsNotReported(t *testing.T) {
	const src = `package main

type a interface{ M() b }

type b interface{ N() int }

type impl struct{}

func (impl) M() b   { return impl{} }
func (impl) N() int { return 0 }

func main() {
	var x a = impl{}
	_ = x.M().N()
}
`

	for _, it := range uimUnusedMethods(t, map[string]string{"p/p.go": src}) {
		t.Errorf("reported %v, want none: both are called in main", it["name"])
	}
}
