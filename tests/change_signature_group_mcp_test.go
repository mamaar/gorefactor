package tests_test

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/mamaar/gorefactor/tests/mcptest"
)

func groupArgs(fn, file string, params ...map[string]any) map[string]any {
	return map[string]any{"function_name": fn, "source_file": file, "subcommand": "group_params", "params": params}
}

func goRun(t *testing.T, dir string) string {
	t.Helper()

	cmd := exec.Command("go", "run", ".")
	cmd.Dir = dir

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go run: %v\n%s", err, out)
	}

	return string(out)
}

func TestChangeSignature_GroupParamsRewritesTheMethodAndItsCallers(t *testing.T) {
	dir := writeInlineWorkspace(t, map[string]string{
		"repo/repo.go": "package repo\n\nimport (\n\t\"context\"\n\t\"fmt\"\n\t\"time\"\n)\n\ntype Repo struct{}\n\ntype ID [2]byte\n\n" +
			"// Commit commits one version.\nfunc (Repo) Commit(\n\tctx context.Context,\n\tnummer, navn string,\n\tfrom time.Time,\n\treleaseID, changeSetID ID,\n) (string, error) {\n" +
			"\treturn fmt.Sprint(nummer, navn, from.IsZero(), releaseID, changeSetID), ctx.Err()\n}\n",
		"app/app.go": "package app\n\nimport (\n\t\"context\"\n\t\"time\"\n\n\tpsql \"example.com/threadmcp/repo\"\n)\n\n" +
			"func Use(ctx context.Context, r psql.Repo, a, b psql.ID) (string, error) {\n\treturn r.Commit(ctx, \"1\", name(), time.Now(), a, b)\n}\n\nfunc name() string { return \"n\" }\n",
		"noimport/n.go":     "package noimport\n\nimport (\n\t\"context\"\n\t\"time\"\n\n\t\"example.com/threadmcp/holder\"\n)\n\nvar _, _ = holder.R.Commit(context.TODO(), \"1\", \"2\", time.Time{}, holder.ID, holder.ID)\n",
		"holder/h.go":       "package holder\n\nimport \"example.com/threadmcp/repo\"\n\nvar (\n\tR  repo.Repo\n\tID repo.ID\n)\n",
		"repo/repo_test.go": "package repo_test\n\nimport (\n\t\"testing\"\n\t\"time\"\n\n\t\"example.com/threadmcp/repo\"\n)\n\nfunc TestCommit(t *testing.T) {\n\t_, _ = repo.Repo{}.Commit(t.Context(), \"1\", \"2\", time.Time{}, repo.ID{1}, repo.ID{2})\n}\n",
		"go.mod":            "module example.com/threadmcp\n\ngo 1.24\n",
	})
	goVets(t, dir, "")

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	changeSigOK(t, sess, groupArgs("Repo.Commit", "repo/repo.go", param("ctx", "context.Context"), param("v", "Version")))

	for _, want := range []string{
		"type Version struct {\n\tNummer      string\n\tNavn        string\n\tFrom        time.Time\n\tReleaseID   ID\n\tChangeSetID ID\n}\n\n// Commit commits one version.\n",
		"func (Repo) Commit(ctx context.Context, v Version) (string, error) {",
		"fmt.Sprint(v.Nummer, v.Navn, v.From.IsZero(), v.ReleaseID, v.ChangeSetID), ctx.Err()",
	} {
		assertFileContains(t, dir, "repo/repo.go", want)
	}

	assertFileContains(t, dir, "app/app.go", "r.Commit(ctx, psql.Version{\n\t\tNummer:      \"1\",\n\t\tNavn:        name(),\n\t\tFrom:        time.Now(),\n\t\tReleaseID:   a,\n\t\tChangeSetID: b,\n\t})")
	assertFileContains(t, dir, "repo/repo_test.go", "repo.Version{")
	assertFileContains(t, dir, "noimport/n.go", "\"example.com/threadmcp/repo\"")
	assertFileContains(t, dir, "noimport/n.go", "holder.R.Commit(context.TODO(), repo.Version{")
	goVets(t, dir, "")
}

func TestChangeSignature_GroupParamsKeepsWhatTheBodyDoes(t *testing.T) {
	const src = `package main

import "fmt"

type point struct{ x, y int }

func main() {
	fmt.Println(f("log", 3, 4, func(i int) int { return i * 10 }, "a", "b"))
	fmt.Println(reused(1, 2), recursive(3, "r", 4))
}

func f(name string, x, y int, cb func(int) int, rest ...string) string {
	p := &x
	*p++
	y += 2
	q := point{x: x, y: y}
	m := map[int]int{x: y}

	for x := range 2 {
		y += x
	}

	inc := func() { y++ }
	inc()

	return fmt.Sprint(name, x, y, q, m, cb(x), rest)
}

func two(n int) (int, error) { return n * 2, nil }

func reused(n, m int) string {
	n, err := two(n + m)
	if err != nil {
		return ""
	}

	n++

	return fmt.Sprint(n, m)
}

func recursive(depth int, s string, n int) string {
	if depth == 0 {
		return fmt.Sprint(s, n)
	}

	return recursive(depth-1, recursive(0, s, n+depth), n*2)
}
`

	dir := writeInlineWorkspace(t, map[string]string{"main.go": src, "go.mod": "module example.com/threadmcp\n\ngo 1.22\n"})
	before := goRun(t, dir)

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	changeSigOK(t, sess, groupArgs("f", "main.go", param("name", "string"), param("in", "input"), param("rest", "...string")))
	changeSigOK(t, sess, groupArgs("reused", "main.go", param("in", "pair")))
	changeSigOK(t, sess, groupArgs("recursive", "main.go", param("depth", "int"), param("v", "Value")))

	for _, want := range []string{
		`f("log", input{x: 3, y: 4, cb: func(i int) int { return i * 10 }}, "a", "b")`,
		"p := &in.x", "in.y += 2", "q := point{x: in.x, y: in.y}", "in.cb(in.x)", "func() { in.y++ }",
		"func reused(in pair) string {\n\tn := in.n\n\n\tn, err := two(n + in.m)",
		"recursive(depth-1, Value{S: recursive(0, Value{S: v.S, N: v.N + depth}), N: v.N * 2})",
	} {
		assertFileContains(t, dir, "main.go", want)
	}

	if after := goRun(t, dir); after != before {
		t.Errorf("output changed from %q to %q", before, after)
	}

	goVets(t, dir, "")
}

func TestChangeSignature_GroupParamsRefusals(t *testing.T) {
	const src = `package p

import "io"

type W struct{}

func (W) Write(p []byte) (int, error) { return 0, nil }

func (W) Copy(dst io.Writer, n, m int) int { return n + m }

type copier interface{ Copy(dst io.Writer, n, m int) int }

type taken struct{}

func f(a, b, c int) int { return a + b + c }

func g() int { return 1 }

func use() int { return f(g(), 2, g()) }

func value(a, b int) {}

var _ = value

func multi(a, b int) {}

func pair() (int, int) { return 1, 2 }

func useMulti() { multi(pair()) }

func variadic(a int, b ...int) {}

func clash(a, A int) {}

func blank(a, _ int) {}

func named(a, b int) int { opts := a; return opts + b }

func global(a, b int) int { return a + b + limit }

const limit = 1

func commented(a, b int) {}

func useCommented() { commented(1 /* one */, 2) }

func generic[T any](a T, b int) {}

func Exported(a, b int) {}

func shadowed(a, b int) {}

func useShadowed() {
	type size struct{}

	_ = size{}

	shadowed(1, 2)
}

type M struct{}

func (M) expr(a, b int) {}

func useExpr() { M.expr(M{}, 1, 2) }
`

	files := map[string]string{
		"p/p.go": src,
		"q/q.go": "package q\n\nimport \"example.com/threadmcp/p\"\n\nfunc Use() { p.Exported(1, 2) }\n",
	}
	dir := writeInlineWorkspace(t, files)
	goVets(t, dir, "")

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	for _, tc := range []struct {
		name, fn string
		params   []map[string]any
		want     string
	}{
		{"satisfies an interface", "W.Copy", []map[string]any{param("dst", "io.Writer"), param("s", "size")}, "copier"},
		{"interface method", "copier.Copy", []map[string]any{param("dst", "io.Writer"), param("s", "size")}, "interface"},
		{"one parameter", "f", []map[string]any{param("a", "int"), param("b", "int"), param("s", "size")}, "at least two"},
		{"func value", "value", []map[string]any{param("s", "size")}, "func value"},
		{"multi-value argument", "multi", []map[string]any{param("s", "size")}, "multi-value"},
		{"variadic", "variadic", []map[string]any{param("s", "size")}, "variadic"},
		{"same field name", "clash", []map[string]any{param("s", "Size")}, "both be the field A"},
		{"blank parameter", "blank", []map[string]any{param("s", "size")}, "no name"},
		{"name used in the body", "named", []map[string]any{param("opts", "size")}, "opts"},
		{"name of something the body uses", "global", []map[string]any{param("limit", "size")}, "limit"},
		{"existing type", "f", []map[string]any{param("s", "taken")}, "taken"},
		{"predeclared type", "f", []map[string]any{param("s", "string")}, "string"},
		{"qualified type", "f", []map[string]any{param("s", "io.Size")}, "io.Size"},
		{"other parameters reordered", "f", []map[string]any{param("c", "int"), param("a", "int"), param("s", "size")}, "order"},
		{"comment between the arguments", "commented", []map[string]any{param("s", "size")}, "comment"},
		{"generic function", "generic", []map[string]any{param("s", "size")}, "type parameters"},
		{"unexported struct for another package", "Exported", []map[string]any{param("s", "size")}, "q.go:5"},
		{"method expression", "M.expr", []map[string]any{param("s", "size")}, "method expression"},
		{"struct name shadowed at a call", "shadowed", []map[string]any{param("s", "size")}, "would introduce type errors"},
		{"no new parameter", "f", []map[string]any{param("a", "int")}, "params must be"},
	} {
		args := groupArgs(tc.fn, "p/p.go", tc.params...)

		res, text := sdCall(t, sess, "change_signature", args)
		if !res.IsError || !strings.Contains(text, tc.want) {
			t.Errorf("%s: want a refusal with %q, got %v %s", tc.name, tc.want, res.IsError, text)
		}
	}

	propagated := groupArgs("W.Copy", "p/p.go", param("dst", "io.Writer"), param("s", "size"))
	propagated["propagate"] = true

	res, text := sdCall(t, sess, "change_signature", propagated)
	if !res.IsError || !strings.Contains(text, "propagate") {
		t.Errorf("propagate: want a refusal, got %v %s", res.IsError, text)
	}

	assertFileUnchanged(t, dir, "p/p.go", src)
	assertFileUnchanged(t, dir, "q/q.go", files["q/q.go"])
}

func TestChangeSignature_GroupParamsKeepsTheOrderArgumentsRunIn(t *testing.T) {
	const src = "package p\n\nfunc f(a, b, c int) int { return a + b + c }\n\nfunc g() int { return 1 }\n\nfunc One() int { return f(g(), 2, 3) }\n\nfunc Two() int { return f(1, g(), g()) }\n"

	dir := writeInlineWorkspace(t, map[string]string{"p/p.go": src})

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	res, text := sdCall(t, sess, "change_signature", groupArgs("f", "p/p.go", param("s", "size"), param("b", "int")))
	if !res.IsError || !strings.Contains(text, "p.go:9") || !strings.Contains(text, "order") || strings.Contains(text, "p.go:7") {
		t.Errorf("want only line 9 refused for the order, got %v %s", res.IsError, text)
	}

	assertFileUnchanged(t, dir, "p/p.go", src)

	changeSigOK(t, sess, groupArgs("f", "p/p.go", param("b", "int"), param("s", "size")))
}

func TestChangeSignature_GroupParamsUnderEveryBuildConfiguration(t *testing.T) {
	dir := writeInlineWorkspace(t, map[string]string{
		"p/f.go":      "//go:build !tagx\n\npackage p\n\nfunc f(a, b int) int { return a + b }\n",
		"p/f_tagx.go": "//go:build tagx\n\npackage p\n\nfunc f(a, b int) int { return a * b }\n\nvar _ = f(3, 4)\n",
		"p/use.go":    "package p\n\nfunc Use() int { return f(1, 2) }\n",
	})

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	changeSigOK(t, sess, groupArgs("f", "p/f.go", param("s", "size")))

	assertFileContains(t, dir, "p/f_tagx.go", "return s.a * s.b")
	assertFileContains(t, dir, "p/f_tagx.go", "f(size{a: 3, b: 4})")
	assertFileContains(t, dir, "p/use.go", "f(size{a: 1, b: 2})")
	goVets(t, dir, "", "tagx")
}
