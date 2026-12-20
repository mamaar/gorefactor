package tests_test

import (
	"strings"
	"testing"

	"github.com/mamaar/gorefactor/tests/mcptest"
)

func TestSafeDelete_RefusesAMethodAnInterfaceNeeds(t *testing.T) {
	const header = "package p\n\ntype saver interface{ Save() error }\n\ntype disk struct{}\n\nfunc (d *disk) Save() error { return nil }\n\nfunc (d *disk) Extra() {}\n\n"

	for _, tc := range []struct {
		name, symbol, uses, test string
		want                     string // the site that blocks, or "" when the delete goes ahead
	}{
		{"assignment", "disk.Save", "var s saver = &disk{}\n\nvar _ = s\n", "", "p.go:11"},
		{"assertion that the type implements it", "disk.Save", "var _ saver = (*disk)(nil)\n", "", "p.go:11"},
		{"argument", "disk.Save", "func keep(saver) {}\n\nfunc Use() { keep(&disk{}) }\n", "", "p.go:13"},
		{"promoted from an embedded field", "disk.Save", "type raid struct{ *disk }\n\nvar _ saver = raid{}\n", "", "p.go:13"},
		{"type assertion", "disk.Save", "func Use(v any) bool { _, ok := v.(saver); return ok }\n\nvar _ = Use(&disk{})\n", "", "p.go:13"},
		{"standard interface behind any", "disk.String", "func (d *disk) String() string { return \"\" }\n\nvar _ = fmt.Sprint(&disk{})\n", "", "p.go:13"},
		{"conversion in a test", "disk.Save", "", "package p\n\nvar _ saver = &disk{}\n", "p_test.go:3"},
		{"conversion in an external test package", "Disk.Save", "type Disk struct{}\n\nfunc (Disk) Save() error { return nil }\n", "package p_test\n\nimport \"example.com/threadmcp/p\"\n\nvar _ interface{ Save() error } = p.Disk{}\n", "p_test.go:5"},
		{"method the interface lacks", "disk.Extra", "var _ saver = &disk{}\n", "", ""},
		{"interface nothing is converted to", "disk.Save", "var _ = disk{}\n", "", ""},
		{"value passed as any in a test", "disk.Save", "", "package p\n\nimport \"testing\"\n\nfunc TestP(t *testing.T) { t.Log(&disk{}) }\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := header + tc.uses
			if strings.Contains(tc.uses, "fmt.") {
				src = strings.Replace(src, "package p\n", "package p\n\nimport \"fmt\"\n", 1)
				tc.want = "p.go:15"
			}

			files := map[string]string{"p/p.go": src}
			if tc.test != "" {
				files["p/p_test.go"] = tc.test
			}

			dir := writeInlineWorkspace(t, files)
			goVets(t, dir, "")

			sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
			defer sess.Close()

			args := map[string]any{"symbol": tc.symbol, "source_file": "p/p.go"}

			res, text := sdCall(t, sess, "safe_delete", args)
			if tc.want == "" {
				if res.IsError {
					t.Errorf("refused: %s", text)
				}

				goVets(t, dir, "")

				return
			}

			if !res.IsError || !strings.Contains(text, tc.want) || !strings.Contains(text, "interface") {
				t.Errorf("want a refusal with %s, got %v %s", tc.want, res.IsError, text)
			}

			assertFileUnchanged(t, dir, "p/p.go", src)
		})
	}
}

func TestSafeDelete_ForcedMethodAnInterfaceNeedsIsListedAsSkipped(t *testing.T) {
	dir := writeInlineWorkspace(t, map[string]string{
		"p/p.go": "package p\n\ntype saver interface{ Save() }\n\ntype disk struct{}\n\nfunc (disk) Save() {}\n\nvar _ saver = disk{}\n",
	})

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	res, text := sdCall(t, sess, "safe_delete", map[string]any{"symbol": "disk.Save", "source_file": "p/p.go", "force": true})
	if res.IsError || !strings.Contains(text, "skipped_sites") || !strings.Contains(text, `"line": 9`) {
		t.Errorf("want success with line 9 in skipped_sites, got %v %s", res.IsError, text)
	}
}

func TestBatchSafeDelete_MethodConvertedOnlyInDeletedCode(t *testing.T) {
	const src = "package p\n\ntype saver interface{ Save() }\n\ntype disk struct{}\n\nfunc (disk) Save() {}\n\n" +
		"func A() saver { return disk{} }\n\nfunc B() any { return disk{} }\n"

	dir, sess := batchSession(t, map[string]string{"p/p.go": src})

	msg := batchError(t, sess, batchArgs(false, sdStep("disk.Save", "p/p.go")))
	if !strings.Contains(msg, "p.go:9") {
		t.Errorf("refusal does not name the conversion: %s", msg)
	}

	assertFileUnchanged(t, dir, "p/p.go", src)
	callJSON(t, sess, "batch_operations", batchArgs(false, sdStep("disk.Save", "p/p.go"), sdStep("A", "p/p.go"), sdStep("B", "p/p.go")))
	assertFileOmits(t, dir, "p/p.go", "Save() {}")
	goVets(t, dir, "")
}

func TestSafeDelete_MethodNamedByAnInterfaceOfTheExternalTestNamesThePackageUnderTest(t *testing.T) {
	files := map[string]string{
		"p/p.go":      "package p\n\nimport \"fmt\"\n\ntype T struct{}\n\nfunc (T) Show() {}\n\nfunc P() { fmt.Println(T{}) }\n",
		"p/p_test.go": "package p_test\n\nimport (\n\t\"testing\"\n\n\t\"example.com/threadmcp/p\"\n)\n\ntype Shower interface{ Show() }\n\nfunc TestX(t *testing.T) { p.P() }\n",
	}
	dir := writeInlineWorkspace(t, files)
	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)

	defer sess.Close()

	res, text := sdCall(t, sess, "safe_delete", map[string]any{"symbol": "T.Show", "source_file": "p/p.go"})
	if !res.IsError || !strings.Contains(text, "the interface p.Shower has a method named Show") {
		t.Errorf("want a refusal naming the interface p.Shower, got %v %s", res.IsError, text)
	}

	assertFileUnchanged(t, dir, "p/p.go", files["p/p.go"])
}
