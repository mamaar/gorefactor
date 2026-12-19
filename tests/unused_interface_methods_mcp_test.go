package tests_test

import (
	"reflect"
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
		if !strings.HasPrefix(it.Reason, want) || !strings.Contains(it.Reason, "safe_delete with propagate") {
			t.Errorf("%s reason = %q, want %q and the propagate hint", it.Name, it.Reason, want)
		}

		if it.SafeToDelete {
			t.Errorf("%s is exported and must not be safe to delete", it.Name)
		}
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
		"p/p.go": "package p\n\ntype store interface{ Save() }\n\nvar V store\n",
		"q/q.go": "package q\n\ntype store interface{ Load() }\n\nvar V store\n",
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
