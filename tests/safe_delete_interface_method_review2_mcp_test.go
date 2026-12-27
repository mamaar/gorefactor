package tests_test

import (
	"strings"
	"testing"

	"github.com/mamaar/gorefactor/tests/mcptest"
)

// sdr2Fields deletes the symbols from decl in a file of its own, as separate steps of
// one batch, and wants decl to have become want with the rest of the file as it was.
func sdr2Fields(t *testing.T, decl, want string, symbols ...string) {
	t.Helper()

	src := "package p\n\n" + decl + "\n\nvar _ = 1\n"
	dir, sess := batchSession(t, map[string]string{"p/p.go": src})
	goVets(t, dir, "")

	steps := make([]string, len(symbols))
	for i, s := range symbols {
		steps[i] = sdStep(s, "p/p.go")
	}

	callJSON(t, sess, "batch_operations", batchArgs(false, steps...))

	assertFileContains(t, dir, "p/p.go", "package p\n\n"+want+"\n\nvar _ = 1\n")
	goVets(t, dir, "")
}

func TestSafeDelete_FieldRemovalKeepsTheNeighbourOfACommentWithStar(t *testing.T) {
	sdr2Fields(t,
		"type T struct {\n\t/* matches pkg/* */ a int\n\tb int /* b */\n\tc int\n}",
		"type T struct {\n\tb int /* b */\n\tc int\n}", "T.a")
	sdr2Fields(t,
		"type I interface {\n\t/* matches pkg/* */ A()\n\tB() /* b */\n\tC()\n}",
		"type I interface {\n\tB() /* b */\n\tC()\n}", "I.A")
}

func TestSafeDelete_FieldRemovalLeavesRawStringsOfTheFieldsThatStay(t *testing.T) {
	sdr2Fields(t,
		"type (\n\tT struct {\n\t\ta int\n\t\tb [len(`x\ny`)]int\n\t}\n\n\tU int\n)",
		"type (\n\tT struct {\n\t\tb [len(`x\ny`)]int\n\t}\n\n\tU int\n)", "T.a")
}

func TestSafeDelete_FieldRemovalLeavesAMultiLineTagAlone(t *testing.T) {
	src := "package p\n\ntype (\n\tT struct {\n\t\ta int\n\t\tb int `x:\"1\nsecond\"`\n\t}\n\n\tU int\n)\n"
	dir := writeInlineWorkspace(t, map[string]string{"p/p.go": src})

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	res, text := sdCall(t, sess, "safe_delete", map[string]any{"symbol": "T.a", "source_file": "p/p.go"})
	if res.IsError {
		t.Fatalf("refused: %s", text)
	}

	assertFileContains(t, dir, "p/p.go", "\t\tb int `x:\"1\nsecond\"`\n")
}

func TestSafeDelete_RemovingOneNameOfAListKeepsTheCommentsOfTheOthers(t *testing.T) {
	for _, tc := range []struct{ name, decl, want, symbol string }{
		{"line comments, middle",
			"type T struct {\n\ta, // the a\n\tb, // the b\n\tc int // the c\n\td int\n}",
			"type T struct {\n\ta, // the a\n\tc int // the c\n\td int\n}", "T.b"},
		{"line comments, first",
			"type T struct {\n\ta, // the a\n\tb, // the b\n\tc int // the c\n}",
			"type T struct {\n\tb, // the b\n\tc int // the c\n}", "T.a"},
		{"block comments",
			"type T struct {\n\ta /* A */, b /* B */, c /* C */ int\n}",
			"type T struct {\n\ta /* A */, c /* C */ int\n}", "T.b"},
		{"block comments, last",
			"type T struct {\n\ta /* A */, b /* B */, c /* C */ int\n}",
			"type T struct {\n\ta /* A */, b /* B */ int\n}", "T.c"},
		{"doc lines",
			"type T struct {\n\t// doc a\n\ta,\n\t// doc b\n\tb,\n\t// doc c\n\tc int\n}",
			"type T struct {\n\t// doc a\n\ta,\n\t// doc c\n\tc int\n}", "T.b"},
		{"doc of the field stays with the name left",
			"type T struct {\n\t// doc ab\n\ta, b int\n}",
			"type T struct {\n\t// doc ab\n\tb int\n}", "T.a"},
	} {
		t.Run(tc.name, func(t *testing.T) { sdr2Fields(t, tc.decl, tc.want, tc.symbol) })
	}
}

func TestBatchSafeDelete_EveryNameOfOneFieldGoes(t *testing.T) {
	sdr2Fields(t, "type T struct {\n\ta, b int\n\tc int\n}", "type T struct {\n\tc int\n}", "T.a", "T.b")
	sdr2Fields(t, "type T struct {\n\ta, b, c int\n}", "type T struct{}", "T.a", "T.c", "T.b")
	sdr2Fields(t, "type T struct {\n\ta, b, c int\n}", "type T struct {\n\tb int\n}", "T.a", "T.c")
}

func TestSafeDelete_RemovingEveryFieldLeavesEmptyBraces(t *testing.T) {
	sdr2Fields(t, "type T struct {\n\ta int // a\n\tb int\n}", "type T struct{}", "T.a", "T.b")
	sdr2Fields(t, "type I interface{ A(); B() }", "type I interface{}", "I.A", "I.B")
}

const sdr2GoMod = "module example.com/threadmcp\n\ngo 1.26\n"

// sdr2Coder returns the files of a package that declares the interface Coder, which
// extra follows, with the packages the cases use imported.
func sdr2Coder(extra string) map[string]string {
	src := "package p\n\nimport (\n\t\"errors\"\n\t\"fmt\"\n\t\"reflect\"\n)\n\nvar (\n\t_ = errors.New\n\t_ = fmt.Sprint\n\t_ = reflect.TypeOf\n)\n\n" +
		strings.TrimPrefix(sdrCoder, "package p\n\n") + extra

	return map[string]string{"p/p.go": src, "go.mod": sdr2GoMod}
}

func TestSafeDelete_InterfaceMethodRefusedWhereGenericsAssertWithoutNamingIt(t *testing.T) {
	for name, extra := range map[string]string{
		"pointer to a type parameter given to errors.As":    "func Find[T any](err error) (T, bool) {\n\tvar t T\n\tok := errors.As(err, &t)\n\treturn t, ok\n}\n\nfunc Use(err error) bool { _, ok := Find[Coder](err); return ok }\n",
		"pointer parameter passed on":                       "func Find[T any](err error, p *T) bool { return errors.As(err, p) }\n\nfunc Use(err error) bool {\n\tvar c Coder\n\treturn Find(err, &c)\n}\n",
		"reflect.TypeOf of a pointer to the parameter":      "func TypeOf[T any]() reflect.Type { return reflect.TypeOf((*T)(nil)).Elem() }\n\nfunc Use() any { return TypeOf[Coder]() }\n",
		"method of a generic type asserts":                  "type Box[T any] struct{ v any }\n\nfunc (b Box[T]) Get() (T, bool) {\n\tt, ok := b.v.(T)\n\treturn t, ok\n}\n\nfunc Use(v any) bool {\n\t_, ok := (Box[Coder]{v}).Get()\n\treturn ok\n}\n",
		"method of a generic type calls one that asserts":   "func As[T any](v any) bool {\n\t_, ok := v.(T)\n\treturn ok\n}\n\ntype Box[T any] struct{ v any }\n\nfunc (b Box[T]) Is() bool { return As[T](b.v) }\n\nfunc Use(v any) bool { return (Box[Coder]{v}).Is() }\n",
		"generic function uses a generic type that asserts": "type Box[T any] struct{ v any }\n\nfunc (b Box[T]) Is() bool {\n\t_, ok := b.v.(T)\n\treturn ok\n}\n\nfunc Is[T any](v any) bool { return Box[T]{v}.Is() }\n\nfunc Use(v any) bool { return Is[Coder](v) }\n",
	} {
		t.Run(name, func(t *testing.T) {
			sdrRefused(t, sdr2Coder(extra), map[string]any{"symbol": "Coder.Code", "source_file": "p/p.go"}, "would match more values")
		})
	}
}

func TestSafeDelete_ImplementationRefusedWhereAGenericAssertionSeesItThroughAnotherInterface(t *testing.T) {
	const impl = "type K interface{ Keep() }\n\ntype e1 struct{}\n\nfunc (e1) Code() int { return 1 }\nfunc (e1) Keep()     {}\n\nfunc Mk() K { return e1{} }\n\n"

	for name, extra := range map[string]string{
		"type parameter constrained by the other interface": "func As[T K](v K) bool {\n\t_, ok := v.(T)\n\treturn ok\n}\n\nfunc Use() bool { return As[Coder](Mk()) }\n",
		"plain assertion": "func Use() bool {\n\t_, ok := Mk().(Coder)\n\treturn ok\n}\n",
	} {
		t.Run(name, func(t *testing.T) {
			sdrRefused(t, sdr2Coder(impl+extra), map[string]any{"symbol": "e1.Code", "source_file": "p/p.go"}, "cannot safely delete")
		})
	}
}

func TestSafeDelete_InterfaceMethodDeletableWhereNothingAssertsToIt(t *testing.T) {
	for name, extra := range map[string]string{
		"expression switch on a type parameter":       "func Same[T comparable](a, b T) bool {\n\tswitch a {\n\tcase b:\n\t\treturn true\n\t}\n\treturn false\n}\n\nfunc Use(a Coder) bool { return Same(a, a) }\n",
		"pointer to a constrained type parameter":     "func Dump[T Coder](t *T) { fmt.Println(t) }\n",
		"constrained type parameter given a concrete": "func Dump[T Coder](t *T) { fmt.Println(t) }\n\nfunc Use() { Dump(&c{}) }\n",
	} {
		t.Run(name, func(t *testing.T) {
			dir, text, failed := sdimDelete(t, sdr2Coder(extra), map[string]any{"symbol": "Coder.Code", "source_file": "p/p.go"})
			if failed {
				t.Fatalf("refused: %s", text)
			}

			assertFileOmits(t, dir, "p/p.go", "\tCode() int\n")
			goVets(t, dir, "")
		})
	}
}

func TestSafeDelete_InterfaceMethodRefusedWhereAConstrainedParameterGetsTheInterface(t *testing.T) {
	extra := "func Dump[T Coder](t *T) { fmt.Println(t) }\n\nfunc Use() {\n\tvar x Coder\n\tDump(&x)\n}\n"
	sdrRefused(t, sdr2Coder(extra), map[string]any{"symbol": "Coder.Code", "source_file": "p/p.go"}, "would match more values")
}

func TestSafeDelete_InterfaceMethodWithTestHelpersInExportTest(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"external test of the package": {
			"p/export_test.go": "package p\n\nfunc NewT() Store { return K() }\n",
			"p/p_ext_test.go":  "package p_test\n\nimport \"example.com/threadmcp/p\"\n\nvar _ = p.NewT().Load()\n",
		},
		"external test of a dependent": {
			"q/q.go":           "package q\n\nimport \"example.com/threadmcp/p\"\n\nfunc load(s p.Store) error { return s.Load() }\n\nfunc Z() error { return load(p.K()) }\n",
			"q/export_test.go": "package q\n\nvar Load = load\n",
			"q/q_ext_test.go":  "package q_test\n\nimport (\n\t\"example.com/threadmcp/p\"\n\t\"example.com/threadmcp/q\"\n)\n\nvar _ = q.Load(p.K())\n",
		},
	} {
		t.Run(name, func(t *testing.T) {
			files["p/p.go"] = sdrP

			dir, text, failed := sdimDelete(t, files, map[string]any{"symbol": "Store.Save", "source_file": "p/p.go"})
			if failed {
				t.Fatalf("refused: %s", text)
			}

			assertFileOmits(t, dir, "p/p.go", "\tSave() error\n")
			goVets(t, dir, "")
		})
	}
}

func TestSafeDelete_ExportTestHelperDoesNotHideARealBreak(t *testing.T) {
	files := map[string]string{
		"p/p.go":           sdrP,
		"p/export_test.go": "package p\n\nfunc NewT() Store { return K() }\n",
		"p/p_ext_test.go":  "package p_test\n\nimport \"example.com/threadmcp/p\"\n\nvar _ interface{ Save() error } = p.NewT()\n",
	}
	args := map[string]any{"symbol": "Store.Save", "source_file": "p/p.go"}

	_, text, failed := sdimDelete(t, files, args)
	if !failed || strings.Contains(text, "undefined: p.NewT") || !strings.Contains(text, "Save") {
		t.Errorf("want a refusal with the true error, got %v %s", failed, text)
	}
}

func TestSafeDelete_ForcedDeleteListsOnlyTheTrueTypeErrorsWithExportTestHelper(t *testing.T) {
	files := map[string]string{
		"p/p.go":           sdrP,
		"p/export_test.go": "package p\n\nfunc NewT() Store { return K() }\n",
		"p/p_ext_test.go":  "package p_test\n\nimport \"example.com/threadmcp/p\"\n\nvar _ = p.NewT().Load()\n",
	}
	dir := writeInlineWorkspace(t, files)
	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)

	defer sess.Close()

	out := callJSON(t, sess, "safe_delete", map[string]any{"symbol": "Store.Save", "source_file": "p/p.go", "force": true})
	if out["skipped_sites"] != nil {
		t.Errorf("want no skipped sites, got %v", out["skipped_sites"])
	}
}

func TestSafeDelete_NameRuleReasonNamesWhereTheNameComesFrom(t *testing.T) {
	// Each Op has a method whose name only the code after the type makes known.
	const head = "package p\n\n"

	const impl = "\ntype a struct{}\n\nfunc (a) Run() {}\n\nvar O Op = a{}\n\n"

	for _, tc := range []struct{ name, src, symbol, want string }{
		{"an imported interface", head + "import (\n\t\"fmt\"\n\t\"io\"\n)\n\ntype Op interface {\n\tReadAt(p []byte, off int64) (int, error)\n\tRun()\n}\n" + impl +
			"func (a) ReadAt([]byte, int64) (int, error) { return 0, nil }\n\nvar _ io.Reader\n\nfunc Show() { fmt.Printf(\"%T\", O) }\n", "Op.ReadAt", "io.ReaderAt"},
		{"a template", head + "import (\n\t\"fmt\"\n\t\"text/template\"\n)\n\ntype Op interface {\n\tZed() string\n\tRun()\n}\n" + impl +
			"func (a) Zed() string { return \"\" }\n\nvar _ = template.Must(template.New(\"x\").Parse(\"{{.Zed}}\"))\n\nfunc Show() { fmt.Printf(\"%T\", O) }\n", "Op.Zed", "template"},
		{"a well-known name", head + "type Op interface {\n\tSwap() string\n\tRun()\n}\n" + impl +
			"func (a) Swap() string { return \"\" }\n\nvar X any = O\n", "Op.Swap", "well-known"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, text, failed := sdimDelete(t, map[string]string{"p/p.go": tc.src}, map[string]any{"symbol": tc.symbol, "source_file": "p/p.go", "propagate": true})

			if !failed || !strings.Contains(text, tc.want) || strings.Contains(text, "some interface of the workspace") {
				t.Errorf("want a refusal that names %q, got %v %s", tc.want, failed, text)
			}
		})
	}
}

func TestUnused_ImplementationStaysWhereAGenericAssertionSeesItThroughAnotherInterface(t *testing.T) {
	src := "package main\n\ntype Coder interface{ Code() int }\n\ntype K interface{ Keep() }\n\ntype e1 struct{}\n\nfunc (e1) Code() int { return 1 }\nfunc (e1) Keep()     {}\n\nfunc Mk() K { return e1{} }\n\n" +
		"func As[T K](v K) bool {\n\t_, ok := v.(T)\n\treturn ok\n}\n\nfunc main() { _ = As[Coder](Mk()) }\n"

	got := uimReported(t, map[string]any{"include_exported": true}, map[string]string{"p/p.go": src, "go.mod": sdr2GoMod})
	if len(got) != 0 {
		t.Errorf("unused = %v, want nothing: the generic assertion may see e1 as a Coder", got)
	}
}
