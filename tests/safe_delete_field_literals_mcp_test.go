package tests_test

import (
	"strings"
	"testing"

	"github.com/mamaar/gorefactor/tests/mcptest"
)

func TestSafeDelete_FieldOnlySetInLiteralsGoesWithItsKeys(t *testing.T) {
	const decls = "package p\n\nimport \"math\"\n\ntype T struct {\n\tA, B int\n\tF    any\n}\n\nvar _ = math.Pi\n\nfunc keep(*T) {}\n"

	for _, tc := range []struct{ name, use, want string }{
		{"only key", "func Use() { keep(&T{F: 1}) }", "func Use() { keep(&T{}) }"},
		{"first", "func Use() { keep(&T{F: 1, A: 2}) }", "func Use() { keep(&T{A: 2}) }"},
		{"middle", "func Use() { keep(&T{A: 1, F: 1, B: 2}) }", "func Use() { keep(&T{A: 1, B: 2}) }"},
		{"last", "func Use() { keep(&T{A: 1, F: 1}) }", "func Use() { keep(&T{A: 1}) }"},
		{"own line", "func Use() {\n\tkeep(&T{\n\t\tA: 1,\n\t\tF: 1, // one\n\t\tB: 2,\n\t})\n}", "func Use() {\n\tkeep(&T{\n\t\tA: 1,\n\t\tB: 2,\n\t})\n}"},
		{"last on its own line", "func Use() {\n\tkeep(&T{\n\t\tA: 1,\n\t\tF: 1,\n\t})\n}", "func Use() {\n\tkeep(&T{\n\t\tA: 1,\n\t})\n}"},
		{"end of a line with others", "func Use() {\n\tkeep(&T{\n\t\tA: 1, F: 1,\n\t\tB: 2,\n\t})\n}", "func Use() {\n\tkeep(&T{\n\t\tA: 1,\n\t\tB: 2,\n\t})\n}"},
		{"value over several lines", "func Use() {\n\tkeep(&T{\n\t\tF: []int{\n\t\t\t1,\n\t\t},\n\t\tA: 1,\n\t})\n}", "func Use() {\n\tkeep(&T{\n\t\tA: 1,\n\t})\n}"},
		{"comment with a comma before the comma", "func Use() { keep(&T{F: 1 /* a, b */, A: 2}) }", "func Use() { keep(&T{A: 2}) }"},
		{"comment after the only key", "func Use() { keep(&T{F: 1 /* a, b */}) }", "func Use() { keep(&T{ /* a, b */ }) }"},
		{"function literal", "func Use() { keep(&T{A: 1, F: func() { println(1) }}) }", "func Use() { keep(&T{A: 1}) }"},
		{"elided type", "func Use() []*T { return []*T{{F: 1}, {A: 1, F: 2}} }", "func Use() []*T { return []*T{{}, {A: 1}} }"},
		{"variable only the key used", "func Use() {\n\tx := 1\n\tkeep(&T{F: x})\n}", "func Use() {\n\tkeep(&T{})\n}"},
		{"import only the key used", "import \"math\"\n\nfunc Use() { keep(&T{F: math.Pi}) }", "func Use() { keep(&T{}) }"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := writeInlineWorkspace(t, map[string]string{"p/t.go": decls, "p/use.go": "package p\n\n" + tc.use + "\n"})
			goVets(t, dir, "")

			sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
			defer sess.Close()

			callJSON(t, sess, "safe_delete", map[string]any{"symbol": "T.F", "source_file": "p/t.go"})

			got, want := readFile(t, dir+"/p/use.go"), "package p\n\n"+tc.want+"\n"
			if got != want {
				t.Errorf("got:\n%s\nwant:\n%s", got, want)
			}

			assertFileOmits(t, dir, "p/t.go", "\tF ")
			goVets(t, dir, "")
		})
	}
}

func TestSafeDelete_FieldSetInLiteralsIsBlockedWhenSomethingMayReadIt(t *testing.T) {
	const decl = "package p\n\nIMPORTS\n\ntype T struct{ A, F int }\n\n"

	for _, tc := range []struct{ name, imports, use, want string }{
		{"read", "", "func Use() int { return T{F: 1}.F }", "found 1 references"},
		{"assigned elsewhere", "", "func Use() { t := T{F: 1}; t.F = 2; _ = t.A }", "found 1 references"},
		{"value with a call", "", "func g() int { return 1 }\n\nvar _ = T{F: g()}", "found 1 references"},
		{"map key", "", "var m = map[T]int{{F: 1}: 1}", "map key"},
		{"map key inside another struct", "", "type K struct{ t [2]T }\n\nvar m = map[K]int{{t: [2]T{{F: 1}}}: 1}", "map key"},
		{"compared", "", "func Use(t T) bool { return t == T{F: 1} }", "compared"},
		{"switched on", "", "func Use(t T) bool {\n\tswitch t {\n\tcase T{F: 1}:\n\t\treturn true\n\t}\n\treturn false\n}", "compared"},
		{"printed", "import \"fmt\"", "func Use() { fmt.Println(T{F: 1}) }", "reflection"},
		{"encoded through a pointer in a slice", "import \"encoding/json\"", "func Use() { _, _ = json.Marshal([]*T{{F: 1}}) }", "reflection"},
		{"encoded inside another struct", "import \"encoding/json\"", "type U struct{ T *T }\n\nfunc Use() { _, _ = json.Marshal(U{&T{F: 1}}) }", "reflection"},
		{"encoded behind another interface", "import \"encoding/json\"", "type I interface{ m() }\n\nfunc (*T) m() {}\n\nfunc Use() {\n\tvar i I = &T{F: 1}\n\t_, _ = json.Marshal(i)\n}", "reflection"},
		{"given to generic code", "", "func show[E any](e E) { println(any(e) == nil) }\n\nfunc Use() { show(T{F: 1}) }", "reflection"},
		{"searched for", "import \"slices\"", "func Use(ts []T) bool { return slices.Contains(ts, T{F: 1}) }", "compared"},
		{"positional literal", "", "var _, _ = T{1, 2}, T{F: 1}", "type errors"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			src := strings.Replace(decl, "IMPORTS\n\n", strings.TrimLeft(tc.imports+"\n\n", "\n"), 1) + tc.use + "\n"
			dir := writeInlineWorkspace(t, map[string]string{"p/p.go": src})
			goVets(t, dir, "")

			sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
			defer sess.Close()

			res, text := sdCall(t, sess, "safe_delete", map[string]any{"symbol": "T.F", "source_file": "p/p.go"})
			if !res.IsError || !strings.Contains(text, tc.want) {
				t.Errorf("want a refusal with %q, got %v %s", tc.want, res.IsError, text)
			}

			assertFileUnchanged(t, dir, "p/p.go", src)
		})
	}
}

func TestSafeDelete_FieldSetInLiteralsIsNotReadByOtherUsesOfItsStruct(t *testing.T) {
	src := "package p\n\nimport (\n\t\"slices\"\n\t\"sort\"\n)\n\ntype T struct{ A, F int }\n\ntype byA []T\n\nfunc (b byA) Len() int           { return len(b) }\nfunc (b byA) Less(i, j int) bool { return b[i].A < b[j].A }\nfunc (b byA) Swap(i, j int)      { b[i], b[j] = b[j], b[i] }\n\n" +
		"func Use(p *T) bool {\n\tts := slices.Clone([]T{{A: 1, F: 2}})\n\tsort.Sort(byA(ts))\n\tm := map[string]T{\"a\": {F: 1}}\n\treturn p == &ts[0] || len(m) > 0\n}\n"
	test := "package p\n\nimport \"testing\"\n\nfunc TestUse(t *testing.T) { t.Log(T{A: 1, F: 3}) }\n"
	dir := writeInlineWorkspace(t, map[string]string{"p/p.go": src, "p/p_test.go": test})
	goVets(t, dir, "")

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	callJSON(t, sess, "safe_delete", map[string]any{"symbol": "T.F", "source_file": "p/p.go"})

	assertFileContains(t, dir, "p/p.go", "[]T{{A: 1}}")
	assertFileContains(t, dir, "p/p.go", "\"a\": {}}")
	assertFileContains(t, dir, "p/p_test.go", "T{A: 1})")
	goVets(t, dir, "")
}

func TestSafeDelete_FieldSetInsideItsOwnValue(t *testing.T) {
	dir := writeInlineWorkspace(t, map[string]string{"p/p.go": "package p\n\ntype L struct {\n\tV    int\n\tNext *L\n}\n\nvar _ = L{V: 1, Next: &L{V: 2, Next: &L{}}}\n"})

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	callJSON(t, sess, "safe_delete", map[string]any{"symbol": "L.Next", "source_file": "p/p.go"})

	assertFileContains(t, dir, "p/p.go", "var _ = L{V: 1}\n")
	goVets(t, dir, "")
}

func TestSafeDelete_ForcedFieldDropsItsKeysAndListsTheReads(t *testing.T) {
	dir := writeInlineWorkspace(t, map[string]string{
		"p/p.go": "package p\n\ntype T struct{ A, F int }\n\nvar v = T{A: 1, F: 2}\n\nfunc Use() int { return v.F }\n",
	})

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	out := callJSON(t, sess, "safe_delete", map[string]any{"symbol": "T.F", "source_file": "p/p.go", "force": true})

	skipped, _ := out["skipped_sites"].([]any)
	if len(skipped) != 1 {
		t.Errorf("want the read in skipped_sites, got %v", out["skipped_sites"])
	}

	assertFileContains(t, dir, "p/p.go", "var v = T{A: 1}\n")
}

func TestSafeDelete_ForcedFieldGoesWhenAPositionalLiteralSurvives(t *testing.T) {
	dir := writeInlineWorkspace(t, map[string]string{
		"p/p.go":   "package p\n\ntype T struct{ A, F int }\n\nvar _ = T{F: 2}\n",
		"p/use.go": "package p\n\nvar _ = T{1, 2}\n",
	})

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	callJSON(t, sess, "safe_delete", map[string]any{"symbol": "T.F", "source_file": "p/p.go", "force": true})

	assertFileContains(t, dir, "p/p.go", "type T struct{ A int }\n\nvar _ = T{}\n")
}

func TestSafeDelete_LiteralStaysAlignedWithoutItsLongestKey(t *testing.T) {
	dir := writeInlineWorkspace(t, map[string]string{
		"p/t.go":   "package p\n\ntype T struct{ A, Long, B int }\n",
		"p/use.go": "package p\n\nvar _ = T{\n\tA:    1,\n\tLong: 2,\n\tB:    3,\n}\n",
	})

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	callJSON(t, sess, "safe_delete", map[string]any{"symbol": "T.Long", "source_file": "p/t.go"})

	assertFileContains(t, dir, "p/use.go", "T{\n\tA: 1,\n\tB: 3,\n}\n")
}

func TestSafeDelete_FieldSetInLiteralsUnderAnotherConfiguration(t *testing.T) {
	dir := writeInlineWorkspace(t, map[string]string{
		"p/p.go":    "package p\n\ntype T struct{ A, F int }\n\nvar _ = T{F: 2}\n",
		"p/tagx.go": "//go:build tagx\n\npackage p\n\nvar _ = T{A: 1, F: 2}\n",
	})

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	callJSON(t, sess, "safe_delete", map[string]any{"symbol": "T.F", "source_file": "p/p.go"})

	assertFileContains(t, dir, "p/tagx.go", "T{A: 1}\n")
	goVets(t, dir, "", "tagx")
}

func TestBatchOperations_SafeDeleteOfTwoFieldsOfOneLiteral(t *testing.T) {
	dir := writeInlineWorkspace(t, map[string]string{
		"p/t.go":   "package p\n\ntype T struct {\n\tF int\n\tA int\n\tG int\n}\n",
		"p/use.go": "package p\n\nvar _ = []T{{A: 1, F: 2, G: 3}, {F: 2, A: 1, G: 3}, {F: 2, G: 3}}\n",
	})

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	callJSON(t, sess, "batch_operations", map[string]any{"operations": []string{sdStep("T.F", "p/t.go"), sdStep("T.G", "p/t.go")}})

	assertFileContains(t, dir, "p/use.go", "[]T{{A: 1}, {A: 1}, {}}")
	goVets(t, dir, "")
}
