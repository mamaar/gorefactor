package tests_test

import (
	"fmt"
	"maps"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mamaar/gorefactor/tests/mcptest"
)

const sdimIface = `package p

// Store keeps things.
type Store interface {
	// Save writes.
	Save() error // trailing
	Load() error
	Close()
}

type disk struct{}

func (d *disk) Save() error { return nil }

func (d *disk) Load() error { return nil }

func (d *disk) Close() {}

var _ Store = &disk{}
`

func sdimDelete(t *testing.T, files map[string]string, args map[string]any) (dir string, res string, failed bool) {
	t.Helper()

	dir = writeInlineWorkspace(t, files)
	goVets(t, dir, "")

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	r, text := sdCall(t, sess, "safe_delete", args)

	return dir, text, r.IsError
}

func TestSafeDelete_InterfaceMethodGoesWithDocAndComment(t *testing.T) {
	dir, text, failed := sdimDelete(t, map[string]string{"p/p.go": sdimIface},
		map[string]any{"symbol": "Store.Save", "source_file": "p/p.go"})
	if failed {
		t.Fatalf("refused: %s", text)
	}

	assertFileContains(t, dir, "p/p.go", "type Store interface {\n\tLoad() error\n\tClose()\n}")
	assertFileOmits(t, dir, "p/p.go", "Save writes")
	assertFileOmits(t, dir, "p/p.go", "trailing")
	assertFileContains(t, dir, "p/p.go", "func (d *disk) Save() error")
	goVets(t, dir, "")
}

func TestSafeDelete_InterfaceMethodRefusedWhileCalledThroughTheInterface(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"call", map[string]string{"p/p.go": sdimIface + "\nfunc Use(s Store) error { return s.Save() }\n"}, "found 1 references"},
		{"call in a test", map[string]string{"p/p.go": sdimIface, "p/p_test.go": "package p\n\nimport \"testing\"\n\nfunc TestUse(t *testing.T) { _ = Store(&disk{}).Save() }\n"}, "found 1 references"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, text, failed := sdimDelete(t, tc.files, map[string]any{"symbol": "Store.Save", "source_file": "p/p.go"})
			if !failed || !strings.Contains(text, tc.want) {
				t.Errorf("want a refusal naming %s, got %v %s", tc.want, failed, text)
			}

			assertFileUnchanged(t, dir, "p/p.go", tc.files["p/p.go"])
		})
	}
}

func TestSafeDelete_ForcedInterfaceMethodListsTheCalls(t *testing.T) {
	src := sdimIface + "\nfunc Use(s Store) error { return s.Save() }\n"
	dir := writeInlineWorkspace(t, map[string]string{"p/p.go": src})

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	out := callJSON(t, sess, "safe_delete", map[string]any{"symbol": "Store.Save", "source_file": "p/p.go", "force": true})

	skipped, _ := out["skipped_sites"].([]any)
	if len(skipped) != 1 {
		t.Errorf("want the call in skipped_sites, got %v", out)
	}

	assertFileOmits(t, dir, "p/p.go", "Save() error // trailing")
}

func TestSafeDelete_InterfaceMethodOnOneLineLeavesTheRest(t *testing.T) {
	for _, tc := range []struct{ name, decl, symbol, want string }{
		{"first of two", "type I interface{ A(); B() }", "I.A", "type I interface{ B() }"},
		{"last of two", "type I interface{ A(); B() }", "I.B", "type I interface{ A() }"},
		{"only method", "type I interface{ A() }", "I.A", "type I interface{}"},
		{"middle of three", "type I interface{ A(); B(); C() }", "I.B", "type I interface {\n\tA()\n\tC()\n}"},
		{"commented", "type I interface{ A() /* a */; B() }", "I.B", "type I interface {\n\tA() /* a */\n}"},
		{"opening brace line", "type I interface { A()\n\tB() }", "I.A", "type I interface {\n\tB()\n}"},
		{"struct field", "type I struct{ A int; B int }", "I.B", "type I struct{ A int }"},
		{"struct first field", "type I struct{ A int; B int }", "I.A", "type I struct{ B int }"},
		{"struct only field", "type I struct{ A int }", "I.A", "type I struct{}"},
		{"embedded in a struct", "type I interface{ A(); B() }\n\ntype S struct{ I; n int }\n\nfunc (s S) A() {}", "I.B", "type I interface{ A() }\n\ntype S struct {\n\tI\n\tn int\n}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := "package p\n\n" + tc.decl + "\n\nvar _ = 1\n"
			dir, text, failed := sdimDelete(t, map[string]string{"p/p.go": src}, map[string]any{"symbol": tc.symbol, "source_file": "p/p.go"})

			if failed {
				t.Fatalf("refused: %s", text)
			}

			assertFileContains(t, dir, "p/p.go", tc.want)
			assertFileContains(t, dir, "p/p.go", "var _ = 1\n")
			goVets(t, dir, "")
		})
	}
}

func TestSafeDelete_InterfaceMethodWithoutPropagateLeavesImplementations(t *testing.T) {
	dir, text, failed := sdimDelete(t, map[string]string{"p/p.go": sdimIface},
		map[string]any{"symbol": "Store.Close", "source_file": "p/p.go"})
	if failed {
		t.Fatalf("refused: %s", text)
	}

	assertFileContains(t, dir, "p/p.go", "func (d *disk) Close() {}")
	assertFileOmits(t, dir, "p/p.go", "\tClose()\n}")
	goVets(t, dir, "")
}

const sdimTwo = `package p

type Store interface {
	Save() error
	Load() error
}

type disk struct{}

func (d *disk) Save() error { return nil }

func (d *disk) Load() error { return nil }

type mem struct{}

func (mem) Save() error { return nil }

func (mem) Load() error { return nil }

var _ Store = &disk{}

var _ Store = mem{}
`

func TestSafeDelete_PropagateDeletesTheInterfaceMethodAndItsImplementations(t *testing.T) {
	for _, symbol := range []string{"Store.Save", "disk.Save", "mem.Save"} {
		t.Run(symbol, func(t *testing.T) {
			dir, text, failed := sdimDelete(t, map[string]string{"p/p.go": sdimTwo},
				map[string]any{"symbol": symbol, "source_file": "p/p.go", "propagate": true})
			if failed {
				t.Fatalf("refused: %s", text)
			}

			assertFileOmits(t, dir, "p/p.go", "Save")
			assertFileContains(t, dir, "p/p.go", "func (d *disk) Load() error")
			assertFileContains(t, dir, "p/p.go", "func (mem) Load() error")
			goVets(t, dir, "")
		})
	}
}

func TestSafeDelete_PropagateRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, src, test, symbol, want string
	}{
		{"direct call of an implementation", sdimTwo + "\nfunc Use(d *disk) error { return d.Save() }\n", "", "Store.Save", "found 1 references"},
		{"call through the interface", sdimTwo + "\nfunc Use(s Store) error { return s.Save() }\n", "", "disk.Save", "found 1 references"},
		{"call in a test", sdimTwo, "package p\n\nimport \"testing\"\n\nfunc TestUse(t *testing.T) { _ = mem{}.Save() }\n", "Store.Save", "found 1 references"},
		{"implementation of a standard interface", "package p\n\ntype Namer interface{ String() string }\n\ntype n struct{}\n\nfunc (n) String() string { return \"\" }\n\nvar _ Namer = n{}\n", "", "Namer.String", "String"},
		{"implementation of an interface outside the workspace", "package p\n\nimport \"io\"\n\ntype W interface{ Write(p []byte) (int, error) }\n\ntype w struct{}\n\nfunc (w) Write(p []byte) (int, error) { return len(p), nil }\n\nvar _ W = w{}\n\nvar _ io.Writer = w{}\n", "", "W.Write", "io.Writer"},
		{"not a method", "package p\n\nfunc F() {}\n", "", "F", "propagate"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := map[string]string{"p/p.go": tc.src}
			if tc.test != "" {
				files["p/p_test.go"] = tc.test
			}

			dir, text, failed := sdimDelete(t, files, map[string]any{"symbol": tc.symbol, "source_file": "p/p.go", "propagate": true})
			if !failed || !strings.Contains(text, tc.want) {
				t.Errorf("want a refusal with %q, got %v %s", tc.want, failed, text)
			}

			assertFileUnchanged(t, dir, "p/p.go", tc.src)
		})
	}
}

func TestSafeDelete_ConversionToTheInterfaceNoLongerNeedsTheImplementation(t *testing.T) {
	src := sdimTwo + "\nfunc Keep() any { return mem{} }\n"
	dir, text, failed := sdimDelete(t, map[string]string{"p/p.go": src},
		map[string]any{"symbol": "mem.Save", "source_file": "p/p.go", "propagate": true})

	if failed {
		t.Fatalf("refused: %s", text)
	}

	assertFileOmits(t, dir, "p/p.go", "Save")
	goVets(t, dir, "")
}

func TestSafeDelete_InterfaceMethodStillDeclaredByAnotherInterfaceBlocks(t *testing.T) {
	for _, tc := range []struct{ name, extra, want string }{
		{"converted to another interface", "type Saver interface{ Save() error }\n\nfunc Use(s Store) Saver { return s }\n", "converted to the interface p.Saver"},
		{"embedded and converted", "type Saver interface{ Save() error }\n\ntype S struct{ Store }\n\nvar _ Saver = S{}\n", "converted to the interface"},
		{"promoted by an embedding type", "type S struct{ Store }\n\nfunc Use(s S) error { return s.Save() }\n", "found 1 references"},
		{"type assertion", "func Use(v any) bool { _, ok := v.(Store); return ok }\n", "type assertion"},
		{"type switch", "func Use(v any) int {\n\tswitch v.(type) {\n\tcase Store:\n\t\treturn 1\n\t}\n\treturn 0\n}\n", "type switch"},
		{"assertion to an embedding interface", "type Both interface {\n\tStore\n\tOther()\n}\n\nfunc Use(v any) bool { _, ok := v.(Both); return ok }\n", "type assertion"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := sdimTwo + "\n" + tc.extra
			dir, text, failed := sdimDelete(t, map[string]string{"p/p.go": src}, map[string]any{"symbol": "Store.Save", "source_file": "p/p.go"})

			if !failed || !strings.Contains(text, tc.want) {
				t.Errorf("want a refusal with %q, got %v %s", tc.want, failed, text)
			}

			assertFileUnchanged(t, dir, "p/p.go", src)
		})
	}
}

func TestSafeDelete_InterfaceMethodAssertionsThatDoNotChangeMeaning(t *testing.T) {
	src := sdimTwo + "\nfunc Use(v any) bool { _, ok := v.(*disk); return ok }\n"
	dir, text, failed := sdimDelete(t, map[string]string{"p/p.go": src}, map[string]any{"symbol": "Store.Save", "source_file": "p/p.go"})

	if failed {
		t.Fatalf("refused: %s", text)
	}

	assertFileOmits(t, dir, "p/p.go", "\tSave() error\n")
	goVets(t, dir, "")
}

func TestSafeDelete_InterfaceMethodConvertedInATestToAnotherInterfaceBlocks(t *testing.T) {
	test := "package p\n\ntype saver interface{ Save() error }\n\nvar _ saver = Store(nil)\n"
	files := map[string]string{"p/p.go": sdimTwo, "p/p_test.go": test}
	dir, text, failed := sdimDelete(t, files, map[string]any{"symbol": "Store.Save", "source_file": "p/p.go"})

	if !failed || !strings.Contains(text, "p_test.go:5 (a value is converted to the interface p.saver") {
		t.Errorf("want a refusal at the conversion in the test, got %v %s", failed, text)
	}

	assertFileUnchanged(t, dir, "p/p.go", sdimTwo)
}

func TestBatchSafeDelete_InterfaceMethodAndImplementationsAsSeparateSteps(t *testing.T) {
	src := sdimTwo + "\nfunc Keep() any { return mem{} }\n"
	dir, sess := batchSession(t, map[string]string{"p/p.go": src})

	callJSON(t, sess, "batch_operations", batchArgs(false,
		sdStep("Store.Save", "p/p.go"), sdStep("disk.Save", "p/p.go"), sdStep("mem.Save", "p/p.go")))

	assertFileOmits(t, dir, "p/p.go", "Save")
	goVets(t, dir, "")
}

func TestBatchSafeDelete_PropagateKey(t *testing.T) {
	dir, sess := batchSession(t, map[string]string{"p/p.go": sdimTwo})

	callJSON(t, sess, "batch_operations", batchArgs(false,
		`{"type":"safe_delete","symbol":"Store.Save","source_file":"p/p.go","propagate":true}`))

	assertFileOmits(t, dir, "p/p.go", "Save")
	goVets(t, dir, "")
}

func TestBatchSafeDelete_ImplementationAloneStillNeededByTheInterface(t *testing.T) {
	dir, sess := batchSession(t, map[string]string{"p/p.go": sdimTwo})

	msg := batchError(t, sess, batchArgs(false, sdStep("mem.Save", "p/p.go")))
	if !strings.Contains(msg, "p.go:") {
		t.Errorf("refusal does not name the conversion: %s", msg)
	}

	assertFileUnchanged(t, dir, "p/p.go", sdimTwo)
}

func TestSafeDelete_InterfaceMethodDeclaredUnderTwoBuildConfigurations(t *testing.T) {
	two := map[string]string{
		"p/i_tagx.go":  "//go:build tagx\n\npackage p\n\ntype I interface {\n\tA()\n\tB()\n}\n",
		"p/i_plain.go": "//go:build !tagx\n\npackage p\n\ntype I interface {\n\tA()\n\tB()\n}\n",
	}
	dir := writeInlineWorkspace(t, two)

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	res, text := sdCall(t, sess, "safe_delete", map[string]any{"symbol": "I.B", "source_file": "p/i_plain.go"})
	if res.IsError {
		t.Fatalf("refused: %s", text)
	}

	assertFileOmits(t, dir, "p/i_plain.go", "B()")
	assertFileOmits(t, dir, "p/i_tagx.go", "B()")
	goVets(t, dir, "", "tagx")
}

// A generic type or function that reaches an asserting one through its
// declaration or signature asserts to its type argument as well.
func TestSafeDelete_InterfaceMethodRefusedWhereAGenericThatAssertsIsReachedThroughADeclaration(t *testing.T) {
	const head = `package p

import "errors"

type Coder interface {
	Code() int
	Extra() string
}

type impl struct{}

func (impl) Code() int     { return 0 }
func (impl) Extra() string { return "" }

func New() Coder { return impl{} }

type Finder[T any] struct{ err error }

func (f Finder[T]) Find() bool {
	var t T
	return errors.As(f.err, &t)
}

`

	for name, use := range map[string]string{
		"field":                 "type Cached[T any] struct{ f Finder[T] }\n\nvar _ = Cached[Coder]{}\n",
		"embedded":              "type Cached[T any] struct{ Finder[T] }\n\nvar _ = Cached[Coder]{}\n",
		"map of pointers":       "type Cached[T any] struct{ m map[string]*Finder[T] }\n\nvar _ = Cached[Coder]{}\n",
		"generic alias":         "type Cached[T any] = Finder[T]\n\nvar _ = Cached[Coder]{}\n",
		"signature of a func":   "func Look[T any](f *Finder[T]) {}\n\nvar _ = Look[Coder]\n",
		"result of a func":      "func Make[T any]() *Finder[T] { return nil }\n\nvar _ = Make[Coder]\n",
		"signature of a method": "type Holder[T any] struct{}\n\nfunc (Holder[T]) Use(f *Finder[T]) {}\n\nvar _ = Holder[Coder]{}\n",
	} {
		t.Run(name, func(t *testing.T) {
			src := head + use
			dir, text, failed := sdimDelete(t, map[string]string{"go.mod": "module example.com/gen\n\ngo 1.24\n", "p/p.go": src}, map[string]any{"symbol": "Coder.Extra", "source_file": "p/p.go"})

			if !failed || !strings.Contains(text, "asserts to it") {
				t.Errorf("want a refusal naming the generic that asserts, got %v %s", failed, text)
			}

			assertFileUnchanged(t, dir, "p/p.go", src)
		})
	}
}

// Under force the type errors are capped per package, with a count of those left out.
func TestSafeDelete_ForcedInterfaceMethodCapsTheTypeErrorsPerPackage(t *testing.T) {
	var b strings.Builder

	b.WriteString("package p\n\ntype a interface {\n\tM() int\n\tKeep()\n}\n\ntype y interface{ M() int }\n\ntype impl struct{}\n\nfunc (impl) M() int { return 0 }\nfunc (impl) Keep()  {}\n\nfunc mk() a { return impl{} }\n\nvar _ = mk\n")

	for i := range 25 {
		fmt.Fprintf(&b, "\nfunc f%d() y { return mk() }\n\nvar _ = f%d\n", i, i)
	}

	dir := writeInlineWorkspace(t, map[string]string{"p/p.go": b.String()})
	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)

	defer sess.Close()

	out := callJSON(t, sess, "safe_delete", map[string]any{"symbol": "a.M", "source_file": "p/p.go", "force": true})
	skipped, _ := out["skipped_sites"].([]any)

	if len(skipped) != 11 {
		t.Fatalf("skipped_sites has %d entries, want 10 and one saying how many were left out: %v", len(skipped), skipped)
	}

	last := skipped[len(skipped)-1].(map[string]any)["reason"].(string)
	if !strings.Contains(last, "15 more") {
		t.Errorf("last entry = %q, want the 15 left out counted", last)
	}
}

// A second build of a workspace package, which the loader hands to packages
// reached through test files, is the package itself, not an imported one: the
// interface being edited does not keep its own method by name.
func TestSafeDelete_InterfaceMethodIsNotKeptByAnotherBuildOfItsPackage(t *testing.T) {
	files := map[string]string{
		"go.mod": "module example.com/lt\n\ngo 1.22\n",
		"p/p.go": `package p

import "fmt"

type I interface {
	M()
	Keep()
}

type t struct{}

func (t) M()    {}
func (t) Keep() {}

type holder struct{ i I }

func Mk() I { return t{} }

func Show() { fmt.Println(holder{Mk()}) }
`,
		"p/in_test.go": "package p\n\nimport (\n\t\"testing\"\n\n\t\"example.com/lt/x\"\n)\n\nfunc TestIn(t *testing.T) { _ = x.X() }\n",
		"x/x.go":       "package x\n\nfunc X() int { return 1 }\n",
		"x/x_test.go":  "package x\n\nimport (\n\t\"testing\"\n\n\t\"example.com/lt/p\"\n\t\"example.com/lt/q\"\n)\n\nfunc TestX(t *testing.T) { _ = q.Run(p.Mk()) }\n",
		"q/q.go":       "package q\n\nimport \"example.com/lt/p\"\n\nfunc Run(i p.I) int { i.Keep(); return 1 }\n",
	}

	for range 6 {
		dir := writeInlineWorkspace(t, files)
		sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)

		r, text := sdCall(t, sess, "safe_delete", map[string]any{"symbol": "I.M", "source_file": "p/p.go", "dry_run": true})
		if r.IsError || strings.Contains(text, "blocking_issue") {
			sess.Close()
			t.Fatalf("refused: %s", text)
		}

		sess.Close()
	}
}

// The type errors a delete causes are mapped back to the lines they have
// before it only for those listed, so a delete that breaks thousands of places
// costs what it does for ten. The first conversion is listed as one.
func TestSafeDelete_ForcedInterfaceMethodWithThousandsOfTypeErrorsListsTenAndCountsTheRest(t *testing.T) {
	var b strings.Builder

	b.WriteString("package p\n\nimport \"io\"\n\ntype Store interface {\n\tClose() error\n\tKeep()\n}\n\n")

	for i := range 16000 {
		fmt.Fprintf(&b, "func F%d(v Store) io.Closer { return v }\n\n", i)
	}

	dir := writeInlineWorkspace(t, map[string]string{
		"go.mod": "module example.com/many\n\ngo 1.22\n",
		"p/p.go": b.String(),
	})
	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)

	defer sess.Close()

	start := time.Now()
	res := callJSON(t, sess, "safe_delete", map[string]any{"symbol": "Store.Close", "source_file": "p/p.go", "force": true, "dry_run": true})
	elapsed := time.Since(start)

	var listed, more int

	for _, s := range res["skipped_sites"].([]any) {
		reason := s.(map[string]any)["reason"].(string)

		switch {
		case strings.Contains(reason, "more in this package"):
			more++
		case strings.HasPrefix(reason, "type error after the deletion"), strings.Contains(reason, "converted to the interface io.Closer"):
			listed++
		}
	}

	if listed != 10 || more != 1 {
		t.Errorf("skipped sites: %d listed and %d counts, want 10 and 1", listed, more)
	}

	if elapsed > 4*time.Second {
		t.Errorf("forced safe_delete took %v, want the type errors mapped only for the ten listed", elapsed)
	}
}

func TestSafeDelete_ForcedInterfaceMethodUnderTwoBuildConfigsListsTenAndOneCount(t *testing.T) {
	file := func(tag string) string {
		var b strings.Builder

		fmt.Fprintf(&b, "//go:build %s\n\npackage p\n\nimport \"io\"\n\n", tag)

		for i := range 12 {
			fmt.Fprintf(&b, "func F%s%d(v Store) io.Closer { return v }\n\n", strings.ReplaceAll(tag, "!", "No"), i)
		}

		return b.String()
	}

	dir := writeInlineWorkspace(t, map[string]string{
		"p/p.go":  "package p\n\ntype Store interface {\n\tClose() error\n\tKeep()\n}\n",
		"p/a.go":  file("tagx"),
		"p/na.go": file("!tagx"),
	})
	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)

	defer sess.Close()

	res := callJSON(t, sess, "safe_delete", map[string]any{"symbol": "Store.Close", "source_file": "p/p.go", "force": true, "dry_run": true})

	listed := make(map[string]int)
	counts := 0

	for _, s := range res["skipped_sites"].([]any) {
		site := s.(map[string]any)
		reason := site["reason"].(string)

		switch {
		case strings.Contains(reason, "14 more in this package"):
			counts++
		case strings.HasPrefix(reason, "type error after the deletion"), strings.Contains(reason, "converted to the interface io.Closer"):
			listed[filepath.Base(site["file"].(string))]++
		}
	}

	// The type errors of one configuration are listed, the first conversion of each.
	if !maps.Equal(listed, map[string]int{"a.go": 10, "na.go": 1}) || counts != 1 {
		t.Errorf("skipped sites: %v listed and %d counts of 14, want 10 in a.go, 1 in na.go and 1 count: %v", listed, counts, res["skipped_sites"])
	}
}
