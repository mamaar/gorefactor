package tests_test

import (
	"strings"
	"testing"

	"github.com/mamaar/gorefactor/tests/mcptest"
)

const fwdF = "package p\n\nfunc f() (int, error) { return 1, nil }\n"

// removeFwd runs remove_return on f, dropping the error, and returns the dir.
func removeFwd(t *testing.T, files map[string]string, propagate bool, keep ...string) (string, bool, string) {
	t.Helper()

	dir := writeInlineWorkspace(t, files)

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	if keep == nil {
		keep = []string{"int"}
	}

	args := returnArgs("f", "p/f.go", "remove_return", keep...)
	args["propagate"] = propagate
	res := changeSig(t, sess, args)

	return dir, res.IsError, errText(res)
}

func TestChangeSignature_RemoveReturnPropagatesToForwarders(t *testing.T) {
	files := map[string]string{
		"p/f.go":   fwdF,
		"p/w.go":   "package p\n\nfunc W(c bool) (int, error) {\n\tif c {\n\t\treturn 0, nil\n\t}\n\treturn f()\n}\n\nfunc W2() (int, error) { return W(true) }\n",
		"p/use.go": "package p\n\nfunc Use() (int, error) {\n\tx, err := W2()\n\tif err != nil {\n\t\treturn 0, err\n\t}\n\ty, err := f()\n\tif err != nil {\n\t\treturn 0, err\n\t}\n\treturn x + y, nil\n}\n",
	}

	t.Run("refused without propagate", func(t *testing.T) {
		dir, isErr, msg := removeFwd(t, files, false)
		if !isErr || !strings.Contains(msg, "w.go:7") || !strings.Contains(msg, "propagate") {
			t.Errorf("want a refusal naming w.go:7 and propagate, got IsError=%v %q", isErr, msg)
		}

		for name, content := range files {
			assertFileUnchanged(t, dir, name, content)
		}
	})

	t.Run("applied with propagate", func(t *testing.T) {
		dir, isErr, msg := removeFwd(t, files, true)
		if isErr {
			t.Fatalf("refused: %s", msg)
		}

		assertFileContains(t, dir, "p/f.go", "func f() int { return 1 }")
		assertFileContains(t, dir, "p/w.go", "func W(c bool) int {\n\tif c {\n\t\treturn 0\n\t}\n\treturn f()\n}")
		assertFileContains(t, dir, "p/w.go", "func W2() int { return W(true) }")
		assertFileContains(t, dir, "p/use.go", "x := W2()\n\ty := f()\n\treturn x + y, nil")
		goVets(t, dir, "")
	})
}

func TestChangeSignature_RemoveOnlyResultTurnsForwardsIntoCalls(t *testing.T) {
	files := map[string]string{
		"p/f.go":   "package p\n\nfunc f() error { return nil }\n",
		"p/w.go":   "package p\n\nfunc W() error { return f() }\n\nfunc V(c bool) error {\n\tif c {\n\t\treturn f() // forwarded\n\t}\n\treturn nil\n}\n\nfunc U(c bool) error {\n\tif c { return f() }\n\treturn nil\n}\n",
		"p/use.go": "package p\n\nfunc Use() {\n\tif err := W(); err != nil {\n\t\tprintln(\"bad\")\n\t}\n\tV(true)\n}\n",
	}

	dir := writeInlineWorkspace(t, files)

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	args := returnArgs("f", "p/f.go", "remove_return")
	args["propagate"] = true
	changeSigOK(t, sess, args)

	assertFileContains(t, dir, "p/w.go", "func W() { f() }")
	assertFileContains(t, dir, "p/w.go", "func V(c bool) {\n\tif c {\n\t\tf()\n\t\treturn // forwarded\n\t}\n}")
	assertFileContains(t, dir, "p/w.go", "func U(c bool) {\n\tif c {\n\t\tf()\n\t\treturn\n\t}\n}")
	assertFileContains(t, dir, "p/use.go", "W()\n\tV(true)\n")
	goVets(t, dir, "")
}

func TestChangeSignature_RemoveReturnForwarderKeepsOwnResultTypes(t *testing.T) {
	files := map[string]string{
		"p/f.go":   fwdF,
		"p/w.go":   "package p\n\nfunc W() (any, error) { return f() }\n",
		"p/use.go": "package p\n\nfunc Use() any {\n\tv, err := W()\n\tif err != nil {\n\t\treturn nil\n\t}\n\treturn v\n}\n",
	}

	dir, isErr, msg := removeFwd(t, files, true)
	if isErr {
		t.Fatalf("refused: %s", msg)
	}

	assertFileContains(t, dir, "p/w.go", "func W() any { return f() }")
	assertFileContains(t, dir, "p/use.go", "v := W()")
	goVets(t, dir, "")
}

func TestChangeSignature_RemoveReturnRefusesForwarderThatWouldLoseAnError(t *testing.T) {
	files := map[string]string{
		"p/f.go": fwdF,
		"p/w.go": "package p\n\nimport \"errors\"\n\nfunc W(c bool) (int, error) {\n\tif c {\n\t\treturn 0, errors.New(\"c\")\n\t}\n\treturn f()\n}\n",
	}

	dir, isErr, msg := removeFwd(t, files, true)
	if !isErr || !strings.Contains(msg, "w.go:7") {
		t.Errorf("want a refusal naming w.go:7, got IsError=%v %q", isErr, msg)
	}

	for name, content := range files {
		assertFileUnchanged(t, dir, name, content)
	}
}

func TestChangeSignature_RemoveReturnRefusesReturnsThatAreNotForwards(t *testing.T) {
	cases := map[string]string{
		"extra value":      "package p\n\nfunc W() (int, int, error) { return 1, f() }\n",
		"nested in a call": "package p\n\nfunc g(int, error) (int, error) { return 0, nil }\n\nfunc W() (int, error) { return g(f()) }\n",
		"func literal":     "package p\n\nfunc W() func() (int, error) { return func() (int, error) { return f() } }\n",
	}
	for name, w := range cases {
		t.Run(name, func(t *testing.T) {
			files := map[string]string{"p/f.go": fwdF, "p/w.go": w}

			dir, isErr, msg := removeFwd(t, files, true)
			if !isErr || !strings.Contains(msg, "w.go:") {
				t.Errorf("want a refusal naming w.go, got IsError=%v %q", isErr, msg)
			}

			for name, content := range files {
				assertFileUnchanged(t, dir, name, content)
			}
		})
	}
}

func TestChangeSignature_RemoveReturnRefusesForwardersItCannotChange(t *testing.T) {
	cases := map[string]struct {
		files map[string]string
		keep  []string
		want  string
	}{
		"generic": {
			files: map[string]string{"p/w.go": "package p\n\nfunc W[T any]() (int, error) { return f() }\n"},
			want:  "type parameters",
		},
		"test entry point": {
			files: map[string]string{"p/w_test.go": "package p\n\nfunc TestW() (int, error) { return f() }\n"},
			want:  "test entry point",
		},
		"func value": {
			files: map[string]string{"p/w.go": "package p\n\nfunc W() (int, error) { return f() }\n\nvar h = W\n"},
			want:  "func value",
		},
		"named results with a bare return": {
			files: map[string]string{"p/w.go": "package p\n\nfunc W(c bool) (n int, err error) {\n\tif c {\n\t\treturn\n\t}\n\treturn f()\n}\n"},
			want:  "bare return",
		},
		"std method": {
			files: map[string]string{
				"p/f.go": "package p\n\nfunc f() string { return \"\" }\n",
				"p/w.go": "package p\n\ntype T struct{}\n\nfunc (T) String() string { return f() }\n",
			},
			keep: []string{},
			want: "String",
		},
		"std method MarshalJSON": {
			files: map[string]string{
				"p/f.go": "package p\n\nfunc f() ([]byte, error) { return nil, nil }\n",
				"p/w.go": "package p\n\ntype T struct{}\n\nfunc (T) MarshalJSON() ([]byte, error) { return f() }\n",
			},
			keep: []string{"[]byte"},
			want: "MarshalJSON",
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			files := map[string]string{"p/f.go": fwdF}
			for k, v := range c.files {
				files[k] = v
			}

			dir, isErr, msg := removeFwd(t, files, true, c.keep...)
			if !isErr || !strings.Contains(msg, c.want) || strings.Contains(msg, "type errors") {
				t.Errorf("want a refusal containing %q, got IsError=%v %q", c.want, isErr, msg)
			}

			for name, content := range files {
				assertFileUnchanged(t, dir, name, content)
			}
		})
	}
}

func TestChangeSignature_RemoveReturnPropagatesThroughForwardingMethodAndInterface(t *testing.T) {
	files := map[string]string{
		"p/f.go":     fwdF,
		"p/iface.go": "package p\n\ntype Runner interface{ Run() (int, error) }\n",
		"p/a.go":     "package p\n\ntype A struct{}\n\nfunc (A) Run() (int, error) { return f() }\n",
		"p/b.go":     "package p\n\ntype B struct{}\n\nfunc (*B) Run() (int, error) { return 2, nil }\n",
		"p/use.go":   "package p\n\nfunc Use(r Runner) int {\n\tx, err := r.Run()\n\tif err != nil {\n\t\treturn 0\n\t}\n\treturn x\n}\n",
	}

	dir, isErr, msg := removeFwd(t, files, true)
	if isErr {
		t.Fatalf("refused: %s", msg)
	}

	assertFileContains(t, dir, "p/iface.go", "Run() int")
	assertFileContains(t, dir, "p/a.go", "func (A) Run() int { return f() }")
	assertFileContains(t, dir, "p/b.go", "func (*B) Run() int { return 2 }")
	assertFileContains(t, dir, "p/use.go", "x := r.Run()")
	goVets(t, dir, "")
}

func TestChangeSignature_RemoveReturnTerminatesOnRecursiveForwarding(t *testing.T) {
	files := map[string]string{
		"p/f.go":   "package p\n\nfunc f(n int) (int, error) {\n\tif n == 0 {\n\t\treturn 0, nil\n\t}\n\treturn g(n - 1)\n}\n\nfunc g(n int) (int, error) { return f(n) }\n",
		"p/use.go": "package p\n\nfunc Use() int {\n\tx, err := f(3)\n\tif err != nil {\n\t\treturn 0\n\t}\n\treturn x\n}\n",
	}

	dir := writeInlineWorkspace(t, files)

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	args := returnArgs("f", "p/f.go", "remove_return", "int")
	args["propagate"] = true
	changeSigOK(t, sess, args)

	assertFileContains(t, dir, "p/f.go", "func f(n int) int {")
	assertFileContains(t, dir, "p/f.go", "func g(n int) int { return f(n) }")
	assertFileContains(t, dir, "p/f.go", "return g(n - 1)")
	assertFileContains(t, dir, "p/use.go", "x := f(3)")
	goVets(t, dir, "")
}

func TestChangeSignature_RemoveReturnForwardersInEveryBuildConfiguration(t *testing.T) {
	dir := writeInlineWorkspace(t, map[string]string{
		"p/f.go":      fwdF,
		"p/w_def.go":  "//go:build !tagx\n\npackage p\n\nfunc W() (int, error) { return f() }\n",
		"p/w_tagx.go": "//go:build tagx\n\npackage p\n\nfunc W() (int, error) { return f() }\n",
		"p/use.go":    "package p\n\nfunc Use() int {\n\tx, err := W()\n\tif err != nil {\n\t\treturn 0\n\t}\n\treturn x\n}\n",
	})

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	args := returnArgs("f", "p/f.go", "remove_return", "int")
	args["propagate"] = true
	changeSigOK(t, sess, args)

	assertFileContains(t, dir, "p/w_def.go", "func W() int { return f() }")
	assertFileContains(t, dir, "p/w_tagx.go", "func W() int { return f() }")
	assertFileContains(t, dir, "p/use.go", "x := W()")
	goVets(t, dir, "", "tagx")
}

func TestChangeSignature_RemoveReturnSeedForwardingAnUnchangedCallStaysRefused(t *testing.T) {
	files := map[string]string{
		"p/f.go": "package p\n\nfunc g() (int, error) { return 1, nil }\n\nfunc f() (int, error) { return g() }\n",
	}

	dir, isErr, msg := removeFwd(t, files, true)
	if !isErr || !strings.Contains(msg, "f.go:5") {
		t.Errorf("want a refusal naming f.go:5, got IsError=%v %q", isErr, msg)
	}

	assertFileUnchanged(t, dir, "p/f.go", files["p/f.go"])
}

func TestChangeSignature_RemoveReturnPropagatesToForwardersInOtherPackagesAndTests(t *testing.T) {
	files := map[string]string{
		"p/f.go":      "package p\n\nfunc F() (int, error) { return 1, nil }\n",
		"q/w.go":      "package q\n\nimport \"example.com/threadmcp/p\"\n\nfunc W() (int, error) { return p.F() }\n",
		"q/w_test.go": "package q\n\nimport \"testing\"\n\nfunc helper() (int, error) { return W() }\n\nfunc TestW(t *testing.T) {\n\tif _, err := helper(); err != nil {\n\t\tt.Fatal(err)\n\t}\n}\n",
	}

	dir := writeInlineWorkspace(t, files)

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	args := returnArgs("F", "p/f.go", "remove_return", "int")
	args["propagate"] = true
	changeSigOK(t, sess, args)

	assertFileContains(t, dir, "q/w.go", "func W() int { return p.F() }")
	assertFileContains(t, dir, "q/w_test.go", "func helper() int { return W() }")
	assertFileContains(t, dir, "q/w_test.go", "helper()\n")
	assertFileOmits(t, dir, "q/w_test.go", "err")
	goVets(t, dir, "")
}

func TestChangeSignature_ForwardRefusalNamesAMethodWithItsReceiver(t *testing.T) {
	for _, tc := range []struct{ name, recv, want string }{
		{"pointer receiver", "*W", "(*W).M"},
		{"value receiver", "W", "W.M"},
		{"function", "", " M "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			decl := "func M() (int, error) { return f() }\n"
			if tc.recv != "" {
				decl = "type W struct{}\n\nfunc (w " + tc.recv + ") M() (int, error) { return f() }\n"
			}

			files := map[string]string{"p/f.go": fwdF, "p/w.go": "package p\n\n" + decl}

			dir, isErr, msg := removeFwd(t, files, false)
			if !isErr || !strings.Contains(msg, "returned by "+strings.TrimSpace(tc.want)+",") {
				t.Errorf("want a refusal saying the call is returned by %s, got IsError=%v %q", tc.want, isErr, msg)
			}

			for name, content := range files {
				assertFileUnchanged(t, dir, name, content)
			}
		})
	}
}
