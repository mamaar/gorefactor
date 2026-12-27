package tests_test

import (
	"fmt"
	"os/exec"
	"strings"
	"testing"

	"github.com/mamaar/gorefactor/tests/mcptest"
)

const inlMain = "package main\n\nimport \"fmt\"\n\n"

// inlineArgs names f, or the method m of T.
func inlineArgs(decl string) (string, map[string]any) {
	if strings.Contains(decl, ") m(") {
		return "inline_method", map[string]any{"method_name": "m", "source_struct": "T", "target_file": "main.go"}
	}

	return "inline_function", map[string]any{"function_name": "f", "source_file": "f.go"}
}

func TestInline_KeepsWhatTheProgramPrints(t *testing.T) {
	const next = "\n\nvar n int\n\nfunc next() int { n++; return n }\n"

	for _, tc := range []struct{ name, decl, main, want, out string }{
		{"body binds looser than the caller", "func f(x int) int { return x + 1 }", "a := 1\nfmt.Println(f(a) * 2)", "(a + 1) * 2", "4"},
		{"argument binds looser than the body", "func f(x int) int { return x * 2 }", "a, b := 1, 2\nfmt.Println(f(a + b))", "(a + b) * 2", "6"},
		{"constant takes the parameter's type", "func f(x float64) float64 { return x }", "fmt.Printf(\"%T\\n\", f(1))", "float64(1)", "float64"},
		{"constant division of floats", "func f(x float64) float64 { return x / 2 }", "fmt.Println(f(1))", "", "0.5"},
		{"constant float sum is not exact", "func f(x, y float64) bool { return x+y == 0.3 }", "fmt.Println(f(0.1, 0.2))", "", "false"},
		{"constant beside a float constant", "func f(x int) int { return x }", "var y float64 = float64(f(7) / 2.0)\nfmt.Println(y)", "", "3"},
		{"constant arithmetic that wraps", "func f(x int) int { return x * 4 / 4 }", "fmt.Println(f(1<<62) == 1<<62)", "", "false"},
		{"constant result takes the result type", "func f() int64 { return 1 }", "fmt.Printf(\"%T\\n\", f())", "int64(1)", "int64"},
		{"nil result takes the result type", "func f() error { return nil }", "err := f()\nfmt.Println(err == nil)", "error(nil)", "true"},
		{"interface parameter", "func f(x any) string { return fmt.Sprintf(\"%T\", x) }", "fmt.Println(f(1))", "Sprintf(\"%T\", 1)", "int"},
		{"call used twice runs once", "func f(x int) int { return x * x }" + next, "fmt.Println(f(next()+1), n)", "", "4 1"},
		{"call used conditionally always runs", "func f(b bool, x int) bool { return b && x > 0 }" + next, "v := f(false, next())\nfmt.Println(v, n)", "", "false 1"},
		{"unused call still runs", "func f(x int) int { return 7 }" + next, "v := f(next())\nfmt.Println(v, n)", "", "7 1"},
		{"calls keep their order", "func f(x, y int) int { return y*10 + x }" + next, "fmt.Println(f(next(), next()))", "", "21"},
		{"calls already in order", "func f(x, y int) int { return x*10 + y }" + next, "fmt.Println(f(next(), next()))", "next()*10 + next()", "12"},
		{"body reads what the argument changes", "func f(x int) int { return n*10 + x }" + next, "fmt.Println(f(next()))", "", "11"},
		{"body reads what the caller changes", "func f() int { return n }" + next, "fmt.Println(f() + next())", "", "1"},
		{"closure keeps the value", "func f(x int) func() int { return func() int { return x } }", "a := 1\ng := f(a)\na = 2\nfmt.Println(g(), a)", "", "1 2"},
		{"closure names shadow the argument", "func f(x int) int { return func() int { y := 5; return x + y }() }", "y := 1\nfmt.Println(f(y))", "", "6"},
		{"parameter written in the body", "func f(x int) { x++; fmt.Println(x) }", "a := 1\nf(a)\nfmt.Println(a)", "x_ := a", "2\n1"},
		{"argument changes during the body", "func f(x int) { n = 9; fmt.Println(x) }" + next, "n = 4\nf(n)", "x_ := n", "4"},
		{"parameter only written in the body", "func f(x int) { x = 2 }", "f(1)\nfmt.Println(0)", "", "0"},
		{"shift takes the result's type", "func f(n int) int { return 1 << n }", "n := 9\nfmt.Println(uint8(f(n) >> 4))", "", "32"},
		{"constant shifted by a variable", "func f(x, n int) int { return x << n }", "n := 9\nfmt.Println(uint8(f(1, n) >> 4))", "", "32"},
		{"several imports the caller lacks", "func f(s string) string { return strings.ToUpper(s) + strconv.Itoa(1) }", "fmt.Println(f(\"x\"))", "", "X1"},
		{"locals of the body stay in it", "func f(x int) { y := x * 2; fmt.Println(y) }", "y := 3\nf(y)\nfmt.Println(y)", "", "6\n3"},
		{"bound constant has the parameter's type", "func f(x int64) { x++; fmt.Printf(\"%T\\n\", x) }", "f(1)", "var x_ int64 = 1", "int64"},
		{"deferred call", "func f(x int) { fmt.Println(x) }", "a := 1\ndefer f(a)\na = 2\nfmt.Println(a)", "", "2\n1"},
		{"result that is not used", "func f(x int) int { return x + 1 }", "f(1)\nfmt.Println(0)", "", "0"},
		{"generic function", "func f[E int | float64](x E) E { return x * 2 }", "a := 1.5\nfmt.Println(f(a), f(2))", "a*2, 2*2", "3 4"},
		{"parameters named alike", "func f(x, x_ int) { x++; x_--; fmt.Println(x, x_) }", "f(1, 5)", "", "2 4"},
		{"nil result nobody uses", "func f() error { return nil }", "f()\nfmt.Println(1)", "", "1"},
		{"call in a package variable", "func f(x int) int { return x + 1 }\n\nvar v = f(1) * 2", "fmt.Println(v, f(1))", "1+1", "4 2"},
		{"constant a generic call infers from", "func id[E any](x E) E { return x }\n\nfunc f(x int64) int64 { return id(x) }", "fmt.Printf(\"%T\\n\", f(5))", "id(int64(5))", "int64"},
		{"value a generic call infers from", "type list []int\n\nfunc id[E any](x E) E { return x }\n\nfunc f(x list) list { return id(x) }", "s := []int{}\nfmt.Printf(\"%T\\n\", f(s))", "id(list(s))", "main.list"},
		{"constant in a method of a generic type", "type T[E any] struct{}\n\nfunc id[E any](x E) E { return x }\n\nfunc (T[E]) m(x E) E { return id(x) }", "var l T[int64]\nfmt.Printf(\"%T\\n\", l.m(5))", "id(int64(5))", "int64"},
		{"type argument given at the generic call", "func id[E any](x E) E { return x }\n\nfunc f(x int64) int64 { return id[int64](x) }", "fmt.Printf(\"%T\\n\", f(5))", "id[int64](5)", "int64"},
		{"constant result a generic call infers from", "func id[E any](x E) E { return x }\n\nfunc f() int64 { return 1 }", "fmt.Printf(\"%T\\n\", id(f()))", "id(int64(1))", "int64"},
		{"call inside another", "func f(x int) int { return x * 2 }", "a := 1\nfmt.Println(f(f(a) + 1))", "f(a*2 + 1)", "6"},
		{"import the caller lacks", "func f(s string) string { return strings.ToUpper(s) }", "fmt.Println(f(\"x\"))", "strings.ToUpper(\"x\")", "X"},

		{"variable only the call used", "func f(x int) int { return 7 }" + next, "a := next()\nfmt.Println(f(a), n)", "{\n\tnext()\n", "7 1"},
		{"several results assigned", "func g(x int) (int, error) { return x + 1, nil }\n\nfunc f(a, b int) (int, error) { return g(b) }", "v, err := f(1, 2)\nfmt.Println(v, err)", "v, err := g(2)", "3 <nil>"},
		{"several results returned", "func g(x int) (int, error) { return x + 1, nil }\n\nfunc f(x int) (int, error) { return g(x * 2) }", "h := func() (int, error) { return f(2) }\nfmt.Println(h())", "return g(2 * 2)", "5 <nil>"},
		{"several results passed on", "func g(x int) (int, error) { return x + 1, nil }\n\nfunc f(x int) (int, error) { return g(x) }", "fmt.Println(f(2))", "fmt.Println(g(2))", "3 <nil>"},
		{"several results nobody uses", "func g(x int) (int, error) { println(x); return x, nil }\n\nfunc f(x int) (int, error) { return g(x) }", "f(2)\nfmt.Println(0)", "\tg(2)", "2\n0"},
		{"several results of other types", "type E struct{}\n\nfunc (*E) Error() string { return \"e\" }\n\nfunc g() (int, *E) { return 1, nil }\n\nfunc f() (int, error) { return g() }", "_, err := f()\nfmt.Println(err == nil)", "func() (int, error) { return g() }()", "false"},
		{"several results of a call used twice", "func g(x, y int) (int, int) { return x, y }\n\nfunc f(x int) (int, int) { return g(x, x) }" + next, "a, b := f(next())\nfmt.Println(a, b)", "func(x int) (int, int) { return g(x, x) }(next())", "1 1"},

		{"method precedence", "type T struct{ n int }\n\nfunc (t T) m(x int) int { return t.n * x }", "t, a := T{2}, 1\nfmt.Println(t.m(a + 1))", "t.n * (a + 1)", "4"},
		{"method with several results", "type T struct{ n int }\n\nfunc (t *T) g(x int) (int, error) { return t.n + x, nil }\n\nfunc (t *T) m(a, x int) (int, error) { return t.g(x) }", "t := &T{2}\nv, err := t.m(0, 1)\nfmt.Println(v, err)", "v, err := t.g(1)", "3 <nil>"},
		{"promoted method reads the embedded field", "type T struct{ n int }\n\ntype O struct {\n\tT\n\tn int\n}\n\nfunc (t T) m() int { return t.n }", "o := O{T{1}, 2}\nfmt.Println(o.m())", "o.T.n", "1"},
		{"receiver address is taken", "type T struct{ n int }\n\nfunc g(t *T) int { return t.n }\n\nfunc (t *T) m() int { return g(t) }", "t := T{3}\nfmt.Println(t.m())", "g(&t)", "3"},
		{"receiver is dereferenced", "type T struct{ n int }\n\nfunc g(t T) int { return t.n }\n\nfunc (t T) m() int { return g(t) }", "t := &T{3}\nfmt.Println(t.m())", "g(*t)", "3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			head := "package main\n\n"
			if strings.Contains(tc.decl, "fmt.") {
				head += "import \"fmt\"\n\n"
			}

			for _, pkg := range []string{"strings", "strconv"} {
				if strings.Contains(tc.decl, pkg+".") {
					head += "import \"" + pkg + "\"\n\n"
				}
			}

			src := inlMain + "func main() {\n\t" + strings.ReplaceAll(tc.main, "\n", "\n\t") + "\n}\n"
			dir := writeInlineWorkspace(t, map[string]string{"f.go": head + tc.decl + "\n", "main.go": src})

			sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
			defer sess.Close()

			tool, args := inlineArgs(tc.decl)
			callJSON(t, sess, tool, args)

			got := readFile(t, dir+"/main.go")
			if got == src || !strings.Contains(got, tc.want) {
				t.Errorf("want %q in:\n%s", tc.want, got)
			}

			cmd := exec.CommandContext(t.Context(), "go", "run", ".")
			cmd.Dir = dir

			out, err := cmd.CombinedOutput()
			if err != nil || strings.TrimSpace(string(out)) != tc.out {
				t.Errorf("prints %q (%v), want %q:\n%s", out, err, tc.out, got)
			}
		})
	}
}

func TestInline_ReportsWhatIsLeftToDo(t *testing.T) {
	for _, tc := range []struct{ name, main, field, want string }{
		{"call inside another", "fmt.Println(f(f(1)))", "warnings", "main.go:6: f(f(1)) is left as a call"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeInlineWorkspace(t, map[string]string{
				"f.go":    "package main\n\nfunc f(x int) int { return 7 }\n",
				"main.go": inlMain + "func main() {\n\t" + strings.ReplaceAll(tc.main, "\n", "\n\t") + "\n}\n",
			})

			sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
			defer sess.Close()

			out := callJSON(t, sess, "inline_function", map[string]any{"function_name": "f", "source_file": "f.go"})

			got := fmt.Sprint(out[tc.field])
			if !strings.Contains(got, tc.want) {
				t.Errorf("%s = %s, want %q", tc.field, got, tc.want)
			}
		})
	}
}

func TestInline_RefusesWhatItCannotKeep(t *testing.T) {
	for _, tc := range []struct{ name, decl, main, want string }{
		{"name means something else at the call", "var base = 10\n\nfunc f(x int) int { return x + base }", "base := 1\nfmt.Println(f(base))", "base means something else"},
		{"body returns early", "func f(x int) {\n\tif x > 0 {\n\t\treturn\n\t}\n\tprintln(x)\n}", "f(1)\nfmt.Println(0)", "return"},
		{"body defers", "func f(x int) { defer println(x); println(0) }", "f(1)\nfmt.Println(0)", "defer"},
		{"result of several statements is used", "func f(x int) int { x++; return x }", "fmt.Println(f(1))", "return"},
		{"several results that are no call", "func f(x int) (int, error) { return x, nil }", "fmt.Println(f(1))", "return"},
		{"several statements in a for clause", "func f(x *int) { *x++; *x++ }", "i := 0\nfor ; i < 4; f(&i) {\n}\nfmt.Println(i)", "one statement"},
		{"type parameter in the body", "func f[E any](x E) any { var z []E; return append(z, x) }", "fmt.Println(f(1))", "type parameter E"},
		{"method of a hidden name", "type T struct{ n int }\n\nfunc g(n int) int { return n }\n\nfunc (t T) m() int { return g(t.n) }", "g := T{1}\nfmt.Println(g.m())", "g means something else"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			src := inlMain + "func main() {\n\t" + strings.ReplaceAll(tc.main, "\n", "\n\t") + "\n}\n"
			dir := writeInlineWorkspace(t, map[string]string{"f.go": "package main\n\n" + tc.decl + "\n", "main.go": src})

			sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
			defer sess.Close()

			tool, args := inlineArgs(tc.decl)

			res, text := sdCall(t, sess, tool, args)
			if !res.IsError || !strings.Contains(text, tc.want) || !strings.Contains(text, "main.go:") {
				t.Errorf("want a refusal with %q and the call's line, got %v %s", tc.want, res.IsError, text)
			}

			assertFileUnchanged(t, dir, "main.go", src)
		})
	}
}
