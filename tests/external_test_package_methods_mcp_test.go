package tests_test

import (
	"strings"
	"testing"

	"github.com/mamaar/gorefactor/tests/mcptest"
)

func externalTestMethodWorkspace(t *testing.T, libDecls string) string {
	t.Helper()

	return writeInlineWorkspace(t, map[string]string{
		"p/p.go": "package p\n\nfunc P() {}\n" + libDecls,
		"p/p_test.go": "package p_test\n\nimport (\n\t\"io\"\n\t\"testing\"\n\n\t\"example.com/threadmcp/p\"\n)\n\n" +
			"type env struct{ log []string }\n\n" +
			"func (e *env) save(who string, n int) int { return n }\n\n" +
			"func (e *env) used(who string) { e.log = append(e.log, who) }\n\n" +
			"func (e *env) Write(b []byte) (int, error) { return 0, nil }\n\n" +
			"type saver interface{ keep(n, unused int) }\n\n" +
			"type disk struct{}\n\nfunc (disk) keep(n, unused int) {}\n\n" +
			"var _ io.Writer = (*env)(nil)\n\n" +
			"func TestP(t *testing.T) {\n\tp.P()\n\n\te := &env{}\n\te.save(\"kari\", 1)\n\te.used(\"kari\")\n\te.used(\"ola\")\n\n\tvar s saver = disk{}\n\ts.keep(1, 2)\n}\n",
	})
}

func TestChangeSignature_MethodOfAnExternalTestPackage(t *testing.T) {
	const file = "p/p_test.go"

	dir := externalTestMethodWorkspace(t, "")
	goVets(t, dir, "")

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	changeSigOK(t, sess, removeParamArgs("env.save", file, param("n", "int")))
	assertFileContains(t, dir, file, "func (e *env) save(n int) int")
	assertFileContains(t, dir, file, "e.save(1)")

	for _, tc := range []struct {
		args map[string]any
		want string
	}{
		{removeParamArgs("env.used", file), "parameter who of used is used in its body"},
		{removeParamArgs("env.Write", file), "io.Writer"},
		{removeParamArgs("disk.keep", file, param("n", "int")), "set propagate"},
	} {
		res, text := sdCall(t, sess, "change_signature", tc.args)
		if !res.IsError || !strings.Contains(text, tc.want) {
			t.Errorf("%v: want an error with %q, got %v %s", tc.args, tc.want, res.IsError, text)
		}
	}

	propagated := removeParamArgs("disk.keep", file, param("n", "int"))
	propagated["propagate"] = true
	changeSigOK(t, sess, propagated)
	assertFileContains(t, dir, file, "type saver interface{ keep(n int) }")
	assertFileContains(t, dir, file, "s.keep(1)")

	goVets(t, dir, "")
}

func TestChangeSignature_ExternalTestMethodNamedLikeOneOfThePackage(t *testing.T) {
	const lib = "\ntype env struct{}\n\nfunc (e *env) save(who string, n int) int { return len(who) + n }\n\nvar _ = (&env{}).save(\"ola\", 2)\n"

	dir := externalTestMethodWorkspace(t, lib)
	goVets(t, dir, "")

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	changeSigOK(t, sess, removeParamArgs("env.save", "p/p_test.go", param("n", "int")))

	assertFileContains(t, dir, "p/p_test.go", "e.save(1)")
	assertFileUnchanged(t, dir, "p/p.go", "package p\n\nfunc P() {}\n"+lib)
	goVets(t, dir, "")
}

func TestRenameMethod_OfAnExternalTestPackage(t *testing.T) {
	dir := externalTestMethodWorkspace(t, "")

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	callJSON(t, sess, "rename_method", map[string]any{"type_name": "env", "method_name": "save", "new_method_name": "store", "package_path": "p"})

	assertFileContains(t, dir, "p/p_test.go", "func (e *env) store(who string, n int) int")
	assertFileContains(t, dir, "p/p_test.go", "e.store(\"kari\", 1)")
	goVets(t, dir, "")
}
