package tests_test

import (
	"maps"
	"strconv"
	"strings"
	"testing"

	"github.com/mamaar/gorefactor/tests/mcptest"
)

const sdrP = `package p

type Store interface {
	Save() error
	Load() error
	Close() error
}

type Mem struct{}

func (Mem) Save() error  { return nil }
func (Mem) Load() error  { return nil }
func (Mem) Close() error { return nil }

func K() Store { return Mem{} }
`

const sdrQImports = "package q\n\nimport (\n\t\"io\"\n\n\t\"example.com/threadmcp/p\"\n)\n\nvar _ io.Closer\n\ntype D interface{ Save() error }\n\n"

// sdrRefused deletes symbol, which must be refused with want and leave every file as it was.
func sdrRefused(t *testing.T, files map[string]string, args map[string]any, want string) {
	t.Helper()

	dir, text, failed := sdimDelete(t, files, args)
	if !failed || !strings.Contains(text, want) {
		t.Errorf("want a refusal with %q, got %v %s", want, failed, text)
	}

	for rel, content := range files {
		if rel != "go.mod" {
			assertFileUnchanged(t, dir, rel, content)
		}
	}
}

func TestSafeDelete_InterfaceMethodChecksEveryPackageThatDependsOnIt(t *testing.T) {
	for _, tc := range []struct {
		name, method string
		files        map[string]string
	}{
		{"conversion in an unedited package", "Save", map[string]string{"q/q.go": sdrQImports + "func F(v p.Store) D { return v }\n"}},
		{"conversion in its test file", "Save", map[string]string{"q/q.go": "package q\n", "q/q_test.go": sdrQImports + "func F(v p.Store) D { return v }\n"}},
		{"io.Closer parameter", "Close", map[string]string{"q/q.go": sdrQImports + "func F(v p.Store) io.Closer { return v }\n"}},
		{"anonymous interface parameter", "Save", map[string]string{"q/q.go": sdrQImports + "func G(x interface{ Save() error }) {}\n\nfunc F(v p.Store) { G(v) }\n"}},
		{"type parameter constraint", "Save", map[string]string{"q/q.go": sdrQImports + "func G[T D](t T) {}\n\nfunc F(v p.Store) { G(v) }\n"}},
		{"embedding interface converted", "Save", map[string]string{"q/q.go": sdrQImports + "type Big interface{ p.Store }\n\nfunc F(b Big) D { return b }\n"}},
		{"external test of the package", "Save", map[string]string{"p/p_ext_test.go": "package p_test\n\nimport \"example.com/threadmcp/p\"\n\nvar _ interface{ Save() error } = p.K()\n"}},
		{"package that depends on it through another", "Save", map[string]string{
			"q/q.go": "package q\n\nimport \"example.com/threadmcp/p\"\n\nfunc Get() p.Store { return p.K() }\n",
			"r/r.go": "package r\n\nimport \"example.com/threadmcp/q\"\n\ntype D interface{ Save() error }\n\nvar _ D = q.Get()\n",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := map[string]string{"p/p.go": sdrP}
			maps.Copy(files, tc.files)

			sdrRefused(t, files, map[string]any{"symbol": "Store." + tc.method, "source_file": "p/p.go"}, "which needs the method")
		})
	}
}

func TestBatchSafeDelete_InterfaceMethodStillNeededThroughAnotherInterfaceRefused(t *testing.T) {
	files := map[string]string{
		"p/p.go": sdrP,
		"q/q.go": "package q\n\nimport \"example.com/threadmcp/p\"\n\ntype D interface{ Save() error }\n\ntype C interface {\n\tp.Store\n\tD\n}\n\nvar _ C = p.Mem{}\n",
	}
	dir, sess := batchSession(t, files)

	msg := batchError(t, sess, batchArgs(false, sdStep("Store.Save", "p/p.go"), sdStep("Mem.Save", "p/p.go")))
	if !strings.Contains(msg, "q.go") {
		t.Errorf("refusal does not name q.go: %s", msg)
	}

	assertFileUnchanged(t, dir, "p/p.go", sdrP)
}

const sdrCoder = `package p

type Coder interface {
	Code() int
	Keep()
}

type c struct{}

func (c) Code() int { return 0 }
func (c) Keep()     {}

var _ Coder = c{}

`

func TestSafeDelete_InterfaceMethodRefusedWhereAssertionsDoNotNameTheInterface(t *testing.T) {
	for name, extra := range map[string]string{
		"errors.As":               "func Use(err error) bool {\n\tvar c Coder\n\treturn errors.As(err, &c)\n}\n",
		"pointer as any":          "func Use() any {\n\tvar c Coder\n\treturn &c\n}\n",
		"reflect.TypeOf":          "func Use() any { return reflect.TypeOf((*Coder)(nil)) }\n",
		"generic assertion":       "func As[T any](v any) bool {\n\t_, ok := v.(T)\n\treturn ok\n}\n\nfunc Use(v any) bool { return As[Coder](v) }\n",
		"generic type switch":     "func As[T any](v any) bool {\n\tswitch v.(type) {\n\tcase T:\n\t\treturn true\n\t}\n\treturn false\n}\n\nfunc Use(v any) bool { return As[Coder](v) }\n",
		"generic through another": "func As[T any](v any) bool {\n\t_, ok := v.(T)\n\treturn ok\n}\n\nfunc Via[T any](v any) bool { return As[T](v) }\n\nfunc Use(v any) bool { return Via[Coder](v) }\n",
		"errors.AsType":           "type ec interface {\n\tCoder\n\terror\n}\n\nfunc Use(err error) bool {\n\t_, ok := errors.AsType[ec](err)\n\treturn ok\n}\n",
		"reflect.TypeFor":         "func Use() any { return reflect.TypeFor[Coder]() }\n",
	} {
		t.Run(name, func(t *testing.T) {
			src := "package p\n\nimport (\n\t\"errors\"\n\t\"reflect\"\n)\n\nvar _ = errors.New\nvar _ = reflect.TypeOf\n\n" + strings.TrimPrefix(sdrCoder, "package p\n\n") + extra
			sdrRefused(t, map[string]string{"p/p.go": src, "go.mod": "module example.com/threadmcp\n\ngo 1.26\n"},
				map[string]any{"symbol": "Coder.Code", "source_file": "p/p.go"}, "would match more values")
		})
	}
}

func TestSafeDelete_InterfaceMethodStaysDeletableWhereOutsideGenericsDoNotAssert(t *testing.T) {
	src := "package p\n\nimport \"slices\"\n\n" + strings.TrimPrefix(sdrCoder, "package p\n\n") +
		"func Id[T any](t T) T { return t }\n\nfunc Use() bool { _ = Id[Coder](nil); return slices.Contains([]Coder{}, nil) }\n"

	dir, text, failed := sdimDelete(t, map[string]string{"p/p.go": src}, map[string]any{"symbol": "Coder.Code", "source_file": "p/p.go"})
	if failed {
		t.Fatalf("refused: %s", text)
	}

	assertFileOmits(t, dir, "p/p.go", "\tCode() int\n")
	goVets(t, dir, "")
}

func TestUnused_InterfaceMethodStaysWhereAssertionsDoNotNameTheInterface(t *testing.T) {
	for name, use := range map[string]string{
		"errors.As":       "func use() {\n\tvar c Coder\n\t_ = errors.As(errors.New(\"x\"), &c)\n}",
		"pointer as any":  "func use() {\n\tvar c Coder\n\tvar a any = &c\n\t_ = a\n}",
		"generic assert":  "func as[T any](v any) bool {\n\t_, ok := v.(T)\n\treturn ok\n}\n\nfunc use() { _ = as[Coder](nil) }",
		"errors.AsType":   "type ec interface {\n\tCoder\n\terror\n}\n\nfunc use() { _, _ = errors.AsType[ec](nil) }",
		"reflect.TypeFor": "func use() { _ = reflect.TypeFor[Coder]() }",
	} {
		t.Run(name, func(t *testing.T) {
			src := "package main\n\nimport (\n\t\"errors\"\n\t\"reflect\"\n)\n\nvar _ = reflect.TypeOf\n\ntype Coder interface{ Code() int }\n\ntype c struct{}\n\nfunc (c) Code() int { return 0 }\n\nvar _ = errors.New\n\nfunc New() Coder { return c{} }\n\nfunc main() {\n\t_ = New()\n\tuse()\n}\n\n" + use + "\n"
			got := uimReported(t, map[string]any{"include_exported": true}, map[string]string{"p/p.go": src, "go.mod": "module example.com/threadmcp\n\ngo 1.26\n"})

			if len(got) != 0 {
				t.Errorf("unused = %v, want nothing", got)
			}
		})
	}
}

const sdrOp = `package p

import "fmt"

type Op interface {
	Name() string
	Run()
}

type a struct{}

func (a) Name() string { return "a" }
func (a) Run()         {}

var O Op = a{}

func Show() { fmt.Printf("%T", O) }
`

func TestSafeDelete_NameRuleReasonSaysTheValueReachesAnOutsideInterface(t *testing.T) {
	_, text, failed := sdimDelete(t, map[string]string{"p/p.go": sdrOp}, map[string]any{"symbol": "Op.Name", "source_file": "p/p.go", "propagate": true})
	if !failed {
		t.Fatalf("want a refusal")
	}

	if strings.Contains(text, "which needs the method") || !strings.Contains(text, "reaches") || !strings.Contains(text, "named Name") {
		t.Errorf("reason does not say the value reaches an outside interface that has a method named Name: %s", text)
	}
}

func TestSafeDelete_RefusalNamesTheDirectReferencesBeforeTheImplicitUses(t *testing.T) {
	src := sdimTwo + "\nfunc Assert(v any) bool { _, ok := v.(Store); return ok }\n\nfunc Use(s Store) error { return s.Save() }\n"
	_, text, failed := sdimDelete(t, map[string]string{"p/p.go": src}, map[string]any{"symbol": "Store.Save", "source_file": "p/p.go"})

	before, _, _ := strings.Cut(src, "func Use(")
	call := strings.Index(text, "p.go:"+strconv.Itoa(1+strings.Count(before, "\n")))
	assertion := strings.Index(text, "type assertion")

	if !failed || call < 0 || assertion < 0 || call > assertion {
		t.Errorf("want the call named as file:line before the assertion, got %v\n%s", failed, text)
	}
}

func TestSafeDelete_RemovalsInOneDeclarationDoNotCollide(t *testing.T) {
	for _, tc := range []struct {
		name, decl, want string
		symbols          []string
	}{
		{"neighbouring methods", "type I interface {\n\tA()\n\tB()\n\tC()\n}", "type I interface {\n\tC()\n}", []string{"I.A", "I.B"}},
		{"all methods", "type I interface {\n\tA()\n\tB()\n}", "type I interface{}", []string{"I.A", "I.B"}},
		{"two methods on one line", "type I interface{ A(); B(); C() }", "type I interface{ C() }", []string{"I.A", "I.B"}},
		{"neighbouring fields", "type I struct {\n\tA int\n\tB int\n\tC int\n}", "type I struct {\n\tC int\n}", []string{"I.A", "I.B"}},
		{"fields on one line", "type I struct{ A int; B int; C int }", "type I struct{ C int }", []string{"I.A", "I.B"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := "package p\n\n" + tc.decl + "\n\nvar _ = 1\n"
			dir, sess := batchSession(t, map[string]string{"p/p.go": src})

			steps := make([]string, len(tc.symbols))
			for i, s := range tc.symbols {
				steps[i] = sdStep(s, "p/p.go")
			}

			callJSON(t, sess, "batch_operations", batchArgs(false, steps...))

			assertFileContains(t, dir, "p/p.go", tc.want)
			assertFileContains(t, dir, "p/p.go", "var _ = 1\n")
			goVets(t, dir, "")
		})
	}
}

func TestBatchSafeDelete_InterfaceMethodAndItsOwnTypeGoTogether(t *testing.T) {
	src := "package p\n\ntype I interface {\n\tA()\n\tB()\n}\n\nvar _ = 1\n"
	dir, sess := batchSession(t, map[string]string{"p/p.go": src})

	callJSON(t, sess, "batch_operations", batchArgs(false, sdStep("I.A", "p/p.go"), sdStep("I", "p/p.go")))

	assertFileOmits(t, dir, "p/p.go", "interface")
	assertFileContains(t, dir, "p/p.go", "var _ = 1")
	goVets(t, dir, "")
}

func TestSafeDelete_PropagateInAFileThatIsNotGofmtClean(t *testing.T) {
	const body = "type I interface {\n\tA()\n\tB()\n}\n\ntype m struct{}\n\nfunc (m) A() {}\n\nfunc (m) B() {}\n\nvar _ I = m{}\n\nvar x  =  1\n"

	for name, src := range map[string]string{
		"crlf":            "package p\r\n\r\n" + strings.ReplaceAll(body, "\n", "\r\n"),
		"extra blank end": "package p\n\n" + body + "\n\n",
		"misformatted":    "package p\n\n" + body,
	} {
		t.Run(name, func(t *testing.T) {
			dir, text, failed := sdimDelete(t, map[string]string{"p/p.go": src}, map[string]any{"symbol": "I.B", "source_file": "p/p.go", "propagate": true})
			if failed {
				t.Fatalf("refused: %s", text)
			}

			assertFileOmits(t, dir, "p/p.go", "B()")
			assertFileContains(t, dir, "p/p.go", "func (m) A() {}")
			goVets(t, dir, "")
		})
	}
}

func TestSafeDelete_PropagateBringsTheImplementationsOfAnotherConfiguration(t *testing.T) {
	dir := writeInlineWorkspace(t, map[string]string{
		"p/i_plain.go": "//go:build !tagx\n\npackage p\n\ntype I interface {\n\tA()\n\tB()\n}\n",
		"p/i_tagx.go":  "//go:build tagx\n\npackage p\n\ntype I interface {\n\tA()\n\tB()\n}\n\ntype y struct{}\n\nfunc (y) A() {}\n\nfunc (y) B() {}\n\nvar _ I = y{}\n",
	})

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	res, text := sdCall(t, sess, "safe_delete", map[string]any{"symbol": "I.B", "source_file": "p/i_plain.go", "propagate": true})
	if res.IsError {
		t.Fatalf("refused: %s", text)
	}

	assertFileOmits(t, dir, "p/i_tagx.go", "B()")
	goVets(t, dir, "", "tagx")
}

func TestSafeDelete_ForcedDeleteListsTheTypeErrorsItLeaves(t *testing.T) {
	files := map[string]string{"p/p.go": sdrP, "q/q.go": sdrQImports + "func F(v p.Store) D { return v }\n"}
	dir := writeInlineWorkspace(t, files)

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	out := callJSON(t, sess, "safe_delete", map[string]any{"symbol": "Store.Save", "source_file": "p/p.go", "force": true})

	skipped, _ := out["skipped_sites"].([]any)

	found := false

	for _, s := range skipped {
		site, _ := s.(map[string]any)
		file, _ := site["file"].(string)
		reason, _ := site["reason"].(string)
		found = found || (strings.HasSuffix(file, "q/q.go") && strings.Contains(reason, "Save"))
	}

	if !found {
		t.Errorf("want the type error in q.go in skipped_sites, got %v", out["skipped_sites"])
	}
}

func TestSafeDelete_InterfaceMethodWithCommentsBesideIt(t *testing.T) {
	for _, tc := range []struct{ name, decl, symbol, gone, kept string }{
		{"trailing block comment", "type I interface{ A() /* a */; B() }", "I.A", "/* a */", "B()"},
		{"leading and trailing", "type I interface{ /* a */ A(); /* b */ B() }", "I.A", "/* a */", "/* b */"},
		{"second of two", "type I interface{ /* a */ A(); /* b */ B() }", "I.B", "/* b */", "/* a */"},
		{"struct trailing", "type I struct{ A int /* a */; B int }", "I.A", "/* a */", "B int"},
		{"struct leading", "type I struct{ /* a */ A int; /* b */ B int }", "I.A", "/* a */", "/* b */"},
		{"own lines", "type I interface {\n\tA() /* a */\n\t/* b */ B()\n}", "I.B", "/* b */", "/* a */"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := "package p\n\n" + tc.decl + "\n\nvar _ = 1\n"
			dir, text, failed := sdimDelete(t, map[string]string{"p/p.go": src}, map[string]any{"symbol": tc.symbol, "source_file": "p/p.go"})

			if failed {
				t.Fatalf("refused: %s", text)
			}

			assertFileOmits(t, dir, "p/p.go", tc.gone)
			assertFileContains(t, dir, "p/p.go", tc.kept)
			assertFileOmits(t, dir, "p/p.go", tc.symbol[2:]+"()")
			goVets(t, dir, "")
		})
	}
}

func TestBatchSafeDelete_InterfaceTypeAndAnImplementationOfItsMethod(t *testing.T) {
	src := "package p\n\ntype Dead interface{ X() }\n\ntype mem struct{}\n\nfunc (mem) X() {}\n\nvar V any = mem{}\n"
	dir, sess := batchSession(t, map[string]string{"p/p.go": src})

	callJSON(t, sess, "batch_operations", batchArgs(false, sdStep("Dead", "p/p.go"), sdStep("mem.X", "p/p.go")))

	assertFileOmits(t, dir, "p/p.go", "X()")
	goVets(t, dir, "")
}

func TestSafeDelete_InterfaceMethodCheckOfDependentsLeavesNothingUnverified(t *testing.T) {
	dir := writeInlineWorkspace(t, map[string]string{
		"p/p.go": sdrP,
		"q/q.go": "package q\n\nimport \"example.com/threadmcp/p\"\n\nfunc F(v p.Store) error { return v.Load() }\n",
	})

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	out := callJSON(t, sess, "safe_delete", map[string]any{"symbol": "Store.Save", "source_file": "p/p.go"})
	if out["skipped_sites"] != nil {
		t.Errorf("want nothing unverified, got %v", out["skipped_sites"])
	}

	goVets(t, dir, "")
}
