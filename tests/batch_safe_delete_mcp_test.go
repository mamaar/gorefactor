package tests_test

import (
	"context"
	"strings"
	"testing"

	"github.com/mamaar/gorefactor/tests/mcptest"
)

func sdStep(symbol, file string) string {
	return `{"type":"safe_delete","symbol":"` + symbol + `","source_file":"` + file + `"}`
}

func sdStepAt(symbol, file, line string) string {
	return `{"type":"safe_delete","symbol":"` + symbol + `","source_file":"` + file + `","line":"` + line + `"}`
}

func batchSession(t *testing.T, files map[string]string) (string, *mcptest.Session) {
	t.Helper()

	dir := writeInlineWorkspace(t, files)
	sess := mcptest.Dial(context.Background(), t, mcpTransport(), dir)
	t.Cleanup(func() { sess.Close() })

	return dir, sess
}

func TestBatchSafeDelete_ClusterWhereDeletedCodeCallsDeletedCodeSucceeds(t *testing.T) {
	dir, sess := batchSession(t, map[string]string{
		"p/live.go": "package p\n\nfunc Live() int { return 1 }\n",
		"p/dead.go": "package p\n\n// A is dead.\nfunc A() int { return B() }\n\n// B is only used by A.\nfunc B() int { return 2 }\n",
	})

	callJSON(t, sess, "batch_operations", batchArgs(false, sdStep("A", "p/dead.go"), sdStep("B", "p/dead.go")))

	assertGone(t, dir, "p/dead.go")
	assertFileContains(t, dir, "p/live.go", "func Live()")
	goVets(t, dir, "")
}

func TestBatchSafeDelete_OutsideReferenceRefusesAndWritesNothing(t *testing.T) {
	live := "package p\n\nfunc Live() int { return B() }\n"
	dead := "package p\n\nfunc A() int { return B() }\n\nfunc B() int { return 2 }\n"
	dir, sess := batchSession(t, map[string]string{"p/live.go": live, "p/dead.go": dead})

	msg := batchError(t, sess, batchArgs(false, sdStep("A", "p/dead.go"), sdStep("B", "p/dead.go")))

	if !strings.Contains(msg, "live.go") {
		t.Errorf("refusal does not name the outside reference: %s", msg)
	}

	assertFileUnchanged(t, dir, "p/live.go", live)
	assertFileUnchanged(t, dir, "p/dead.go", dead)
}

func TestBatchSafeDelete_ReferenceFromAnotherBuildConfigurationRefuses(t *testing.T) {
	dead := "package p\n\nfunc A() int { return 1 }\n\nfunc Keep() {}\n"
	dir, sess := batchSession(t, map[string]string{
		"p/dead.go":      dead,
		"p/use_tagx.go":  "//go:build tagx\n\npackage p\n\nfunc UseTagx() int { return A() }\n",
		"p/use_plain.go": "package p\n\nfunc Use() {}\n",
	})

	batchError(t, sess, batchArgs(false, sdStep("A", "p/dead.go")))
	assertFileUnchanged(t, dir, "p/dead.go", dead)
}

func TestBatchSafeDelete_TwoDeletionsInOneFileKeepTheRest(t *testing.T) {
	dir, sess := batchSession(t, map[string]string{
		"p/f.go": "package p\n\nfunc A() {}\n\nfunc Keep() int { return 1 }\n\nfunc B() {}\n",
	})

	callJSON(t, sess, "batch_operations", batchArgs(false, sdStep("A", "p/f.go"), sdStep("B", "p/f.go")))

	assertFileContains(t, dir, "p/f.go", "func Keep() int")
	assertFileOmits(t, dir, "p/f.go", "func A")
	assertFileOmits(t, dir, "p/f.go", "func B")
	goVets(t, dir, "")
}

func TestBatchSafeDelete_FileLeftWithOnlyImportsIsDeletedAndImportsOfSurvivorsGo(t *testing.T) {
	dir, sess := batchSession(t, map[string]string{
		"p/empty.go": "package p\n\nimport (\n\t\"fmt\"\n\t\"strings\"\n)\n\nfunc A() string { return strings.ToUpper(\"a\") }\n\nfunc B() { fmt.Println(A()) }\n",
		"p/part.go":  "package p\n\nimport (\n\t\"os\"\n\t\"strings\"\n)\n\nfunc C() string { return strings.ToUpper(\"c\") }\n\nfunc Keep() { _ = os.Args }\n",
	})

	callJSON(t, sess, "batch_operations", batchArgs(false,
		sdStep("A", "p/empty.go"), sdStep("B", "p/empty.go"), sdStep("C", "p/part.go")))

	assertGone(t, dir, "p/empty.go")
	assertFileOmits(t, dir, "p/part.go", "strings")
	assertFileContains(t, dir, "p/part.go", "\"os\"")
	goVets(t, dir, "")
}

func TestBatchSafeDelete_DocCommentGoesWithTheDeclaration(t *testing.T) {
	dir, sess := batchSession(t, map[string]string{
		"p/f.go": "package p\n\n// Dead does nothing.\n// Second line.\nfunc Dead() {}\n\n// Live does something.\nfunc Live() {}\n",
	})

	callJSON(t, sess, "batch_operations", batchArgs(false, sdStep("Dead", "p/f.go")))

	assertFileOmits(t, dir, "p/f.go", "Dead")
	assertFileOmits(t, dir, "p/f.go", "Second line")
	assertFileContains(t, dir, "p/f.go", "// Live does something.\nfunc Live()")
}

func TestBatchSafeDelete_GroupedConstRemovesOnlyItsSpec(t *testing.T) {
	dir, sess := batchSession(t, map[string]string{
		"p/c.go": "package p\n\nconst (\n\tX = 1\n\tY = 2\n\tZ = 3\n)\n\nvar V = X + Z\n",
	})

	callJSON(t, sess, "batch_operations", batchArgs(false, sdStep("Y", "p/c.go")))

	assertFileOmits(t, dir, "p/c.go", "Y")
	assertFileContains(t, dir, "p/c.go", "X = 1")
	assertFileContains(t, dir, "p/c.go", "Z = 3")
	goVets(t, dir, "")
}

func TestBatchSafeDelete_EveryNameOfAGroupRemovesTheGroup(t *testing.T) {
	dir, sess := batchSession(t, map[string]string{
		"p/c.go": "package p\n\nconst (\n\tY = 2\n\tZ = 3\n)\n\nfunc Live() {}\n",
	})

	callJSON(t, sess, "batch_operations", batchArgs(false, sdStep("Y", "p/c.go"), sdStep("Z", "p/c.go")))

	assertFileOmits(t, dir, "p/c.go", "const")
	assertFileContains(t, dir, "p/c.go", "func Live()")
	goVets(t, dir, "")
}

func TestBatchSafeDelete_LinePicksOneMethodOfSeveralTypes(t *testing.T) {
	src := "package p\n\ntype A struct{}\n\ntype B struct{}\n\nfunc (A) M() {}\n\nfunc (B) M() {}\n"
	dir, sess := batchSession(t, map[string]string{"p/f.go": src})

	msg := batchError(t, sess, batchArgs(true, sdStep("M", "p/f.go")))
	if !strings.Contains(msg, "ambiguous") {
		t.Errorf("want an ambiguity error without a line: %s", msg)
	}

	callJSON(t, sess, "batch_operations", batchArgs(false, sdStepAt("M", "p/f.go", "9")))

	assertFileContains(t, dir, "p/f.go", "func (A) M() {}")
	assertFileOmits(t, dir, "p/f.go", "func (B) M()")
}

func TestBatchSafeDelete_TypeDotMethodNamesAMethod(t *testing.T) {
	dir, sess := batchSession(t, map[string]string{
		"p/f.go": "package p\n\ntype A struct{}\n\ntype B struct{}\n\nfunc (A) M() {}\n\nfunc (B) M() {}\n",
	})

	callJSON(t, sess, "batch_operations", batchArgs(false, sdStep("B.M", "p/f.go")))

	assertFileContains(t, dir, "p/f.go", "func (A) M() {}")
	assertFileOmits(t, dir, "p/f.go", "func (B) M()")
}

func TestBatchSafeDelete_DeletingATypeDeletesItsMethods(t *testing.T) {
	dir, sess := batchSession(t, map[string]string{
		"p/f.go": "package p\n\ntype T struct{}\n\nfunc (T) M() {}\n\nfunc Live() {}\n",
	})

	callJSON(t, sess, "batch_operations", batchArgs(false, sdStep("T", "p/f.go")))

	assertFileOmits(t, dir, "p/f.go", "T")
	assertFileContains(t, dir, "p/f.go", "func Live()")
}

func TestBatchSafeDelete_TestFunctionAndItsHelperGoTogether(t *testing.T) {
	dir, sess := batchSession(t, map[string]string{
		"p/p.go":      "package p\n\nfunc Live() int { return 1 }\n\nfunc dead() int { return 2 }\n",
		"p/p_test.go": "package p\n\nimport \"testing\"\n\nfunc TestLive(t *testing.T) {\n\tif Live() != 1 {\n\t\tt.Fatal()\n\t}\n}\n\nfunc TestDead(t *testing.T) {\n\tif deadWant() != dead() {\n\t\tt.Fatal()\n\t}\n}\n\nfunc deadWant() int { return 2 }\n",
	})

	callJSON(t, sess, "batch_operations", batchArgs(false,
		sdStep("dead", "p/p.go"), sdStep("TestDead", "p/p_test.go"), sdStep("deadWant", "p/p_test.go")))

	assertFileOmits(t, dir, "p/p.go", "dead")
	assertFileOmits(t, dir, "p/p_test.go", "Dead")
	assertFileContains(t, dir, "p/p_test.go", "func TestLive")
	goVets(t, dir, "")
}

func TestBatchSafeDelete_DryRunWritesNothingAndShowsDiffs(t *testing.T) {
	src := "package p\n\nfunc A() {}\n\nfunc Keep() {}\n"
	dir, sess := batchSession(t, map[string]string{"p/f.go": src})

	out := callJSON(t, sess, "batch_operations", batchArgs(true, sdStep("A", "p/f.go")))

	if out["diffs"] == nil {
		t.Errorf("dry run returned no diffs: %v", out)
	}

	assertFileUnchanged(t, dir, "p/f.go", src)
}

func TestBatchSafeDelete_SymbolMissingFromItsFileNamesTheStep(t *testing.T) {
	src := "package p\n\nfunc A() {}\n"
	dir, sess := batchSession(t, map[string]string{"p/f.go": src})

	msg := batchError(t, sess, batchArgs(false, sdStep("A", "p/f.go"), sdStep("Nope", "p/f.go")))
	if !strings.Contains(msg, "step 2") {
		t.Errorf("error does not name step 2: %s", msg)
	}

	assertFileUnchanged(t, dir, "p/f.go", src)
}

func TestBatchSafeDelete_GeneratedFileIsRefused(t *testing.T) {
	src := genHeader + "package p\n\nfunc A() {}\n"
	dir, sess := batchSession(t, map[string]string{"p/gen.go": src, "p/live.go": "package p\n\nfunc Live() {}\n"})

	batchError(t, sess, batchArgs(false, sdStep("A", "p/gen.go")))
	assertFileUnchanged(t, dir, "p/gen.go", src)
}

func TestBatchSafeDelete_SharesABatchWithARename(t *testing.T) {
	dir, sess := batchSession(t, map[string]string{
		"p/f.go": "package p\n\nfunc Dead() {}\n\nfunc Old() {}\n",
		"p/u.go": "package p\n\nfunc Use() { Old() }\n",
	})

	callJSON(t, sess, "batch_operations", batchArgs(false,
		sdStep("Dead", "p/f.go"), `{"type":"rename_symbol","symbol":"Old","new_name":"New"}`))

	assertFileOmits(t, dir, "p/f.go", "Dead")
	assertFileContains(t, dir, "p/f.go", "func New()")
	assertFileContains(t, dir, "p/u.go", "New()")
	goVets(t, dir, "")
}
