package tests_test

import (
	"strings"
	"testing"

	"github.com/mamaar/gorefactor/tests/mcptest"
)

// removeOf runs remove_return with propagate on fn and returns the dir and the refusal, if any.
func removeOf(t *testing.T, files map[string]string, fn, file string, keep ...string) (string, bool, string) {
	t.Helper()

	dir := writeInlineWorkspace(t, files)

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	args := returnArgs(fn, file, "remove_return", keep...)
	args["propagate"] = true
	res := changeSig(t, sess, args)

	return dir, res.IsError, errText(res)
}

// wantRefusedUnchanged fails unless the removal was refused with a reason that
// has every want, in our words, and left every file as it was.
func wantRefusedUnchanged(t *testing.T, files map[string]string, dir string, isErr bool, msg string, wants ...string) {
	t.Helper()

	if !isErr {
		t.Errorf("applied, want a refusal containing %q", wants)
	}

	for _, w := range wants {
		if !strings.Contains(msg, w) {
			t.Errorf("refusal %q lacks %q", msg, w)
		}
	}

	for _, bad := range []string{"type errors", "undefined", "overlapping", "syntax error", "disagree"} {
		if strings.Contains(msg, bad) {
			t.Errorf("refusal %q is a raw %q error", msg, bad)
		}
	}

	for name, content := range files {
		assertFileUnchanged(t, dir, name, content)
	}
}

const errXFile = "package p\n\nimport \"errors\"\n\nvar errX = errors.New(\"x\")\n"

const useW = "package p\n\nfunc Use() int {\n\tx, err := W()\n\tif err != nil {\n\t\treturn 0\n\t}\n\treturn x\n}\n"

func TestChangeSignature_RemoveReturnForwarderLosesAnErrorInAnotherBuildConfiguration(t *testing.T) {
	forward := "package p\n\nfunc W() (int, error) { return f() }\n"
	loses := "package p\n\nfunc W() (int, error) { return 0, errX }\n"

	cases := map[string]map[string]string{
		"forwarding file is !tagx": {"p/w_a.go": "//go:build !tagx\n\n" + forward, "p/w_b.go": "//go:build tagx\n\n" + loses},
		"forwarding file is tagx":  {"p/w_a.go": "//go:build tagx\n\n" + forward, "p/w_b.go": "//go:build !tagx\n\n" + loses},
	}
	for name, extra := range cases {
		t.Run(name, func(t *testing.T) {
			files := map[string]string{"p/f.go": fwdF, "p/x.go": errXFile, "p/use.go": useW}
			for k, v := range extra {
				files[k] = v
			}

			dir, isErr, msg := removeFwd(t, files, true)
			wantRefusedUnchanged(t, files, dir, isErr, msg, "w_b.go:", "error")
		})
	}
}

func TestChangeSignature_RemoveReturnDoesNotLoseTheDeclarationOfAReusedError(t *testing.T) {
	const h = "func h() error { return nil }\n\nfunc k() (int, error) { return 1, nil }\n\n"

	body := "\t\ta, err := f()\n\t\tif err != nil {\n\t\t\treturn err\n\t\t}\n\t\tb, err := f()\n\t\tif err != nil {\n\t\t\treturn err\n\t\t}\n\t\t%s\n\t\tprintln(a, b)\n"
	third := "err = h()\n\t\tif err != nil {\n\t\t\treturn err\n\t\t}"
	keep := "c, err := k()\n\t\tif err != nil {\n\t\t\treturn err\n\t\t}\n\t\tprintln(c)"

	wrap := map[string]string{
		"loop":    "package p\n\n" + h + "func Use(xs []int) error {\n\tvar err error\n\tfor range xs {\n%s\t}\n\treturn err\n}\n",
		"if body": "package p\n\n" + h + "func Use(c bool) error {\n\tvar err error\n\tif c {\n%s\t}\n\treturn err\n}\n",
	}

	for name, w := range wrap {
		t.Run(name+" refuses the write that no longer has a declaration", func(t *testing.T) {
			use := strings.Replace(w, "%s", strings.Replace(body, "%s", third, 1), 1)
			files := map[string]string{"p/f.go": foldF, "p/use.go": use}

			dir, isErr, msg := removeOf(t, files, "f", "p/f.go", "int")
			wantRefusedUnchanged(t, files, dir, isErr, msg, "use.go:", "err is assigned here")
		})

		t.Run(name+" keeps a later := that declares the error again", func(t *testing.T) {
			use := strings.Replace(w, "%s", strings.Replace(body, "%s", keep, 1), 1)

			dir := removeErrorFolds(t, use)
			assertFileContains(t, dir, "p/use.go", "a := f()\n")
			assertFileContains(t, dir, "p/use.go", "b := f()\n")
			assertFileContains(t, dir, "p/use.go", "c, err := k()\n")
		})
	}
}

func TestChangeSignature_RemoveReturnRefusesAResultNameUsedInTheBody(t *testing.T) {
	cases := map[string]struct {
		files map[string]string
		fn    string
		keep  []string
	}{
		"forwarder with one result": {
			files: map[string]string{
				"p/f.go": "package p\n\nfunc f() error { return nil }\n",
				"p/w.go": "package p\n\nimport \"errors\"\n\nfunc W() (err error) {\n\tdefer func() { err = errors.New(\"p\") }()\n\treturn f()\n}\n",
			},
			fn: "f",
		},
		"forwarder with several results": {
			files: map[string]string{
				"p/f.go": fwdF,
				"p/w.go": "package p\n\nimport \"errors\"\n\nfunc W() (n int, err error) {\n\tdefer func() { err = errors.New(\"p\") }()\n\treturn f()\n}\n",
			},
			fn: "f", keep: []string{"int"},
		},
		"read of the name": {
			files: map[string]string{
				"p/f.go": fwdF,
				"p/w.go": "package p\n\nfunc W() (n int, err error) {\n\tdefer func() { println(err) }()\n\treturn f()\n}\n",
			},
			fn: "f", keep: []string{"int"},
		},
		"the named function itself": {
			files: map[string]string{
				"p/f.go": "package p\n\nfunc f() (n int, err error) {\n\tdefer func() { err = nil }()\n\treturn 1, nil\n}\n",
			},
			fn: "f", keep: []string{"int"},
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			dir, isErr, msg := removeOf(t, c.files, c.fn, "p/f.go", c.keep...)
			wantRefusedUnchanged(t, c.files, dir, isErr, msg, "err", ".go:")
		})
	}

	t.Run("a variable of the same name is not the result", func(t *testing.T) {
		files := map[string]string{
			"p/f.go": fwdF,
			"p/w.go": "package p\n\nvar e error\n\nfunc W() (n int, e error) {\n\tfunc() { e := 1; _ = e }()\n\treturn f()\n}\n\nfunc V() (int, error) {\n\te = nil\n\treturn f()\n}\n",
		}

		dir, isErr, msg := removeOf(t, files, "f", "p/f.go", "int")
		if isErr {
			t.Fatalf("refused: %s", msg)
		}

		assertFileContains(t, dir, "p/w.go", "func W() (n int) {")
		assertFileContains(t, dir, "p/w.go", "func V() int {")
		goVets(t, dir, "")
	})
}

func TestChangeSignature_RemoveReturnRefusesAForwardedConcreteTypeAsAnInterface(t *testing.T) {
	files := map[string]string{
		"p/f.go": "package p\n\ntype E struct{}\n\nfunc (*E) Error() string { return \"\" }\n\nfunc f() (int, *E) { return 1, nil }\n",
		"p/w.go": "package p\n\nfunc W() (int, error) { return f() }\n",
	}

	dir, isErr, msg := removeOf(t, files, "f", "p/f.go", "int")
	wantRefusedUnchanged(t, files, dir, isErr, msg, "w.go:3", "interface")
}

func TestChangeSignature_RemoveReturnRewritesForwardersWithAResultList(t *testing.T) {
	const f3 = "package p\n\nfunc f() (int, string, error) { return 1, \"\", nil }\n"

	cases := map[string]struct {
		files map[string]string
		fn    string
		keep  []string
		want  map[string]string
	}{
		"unnamed results": {
			files: map[string]string{"p/f.go": f3, "p/w.go": "package p\n\nfunc W() (int, string, error) { return f() }\n"},
			fn:    "f", keep: []string{"int", "string"},
			want: map[string]string{"p/w.go": "func W() (int, string) { return f() }"},
		},
		"named results": {
			files: map[string]string{"p/f.go": fwdF, "p/w.go": "package p\n\nfunc W() (n int, err error) { return f() }\n"},
			fn:    "f", keep: []string{"int"},
			want: map[string]string{"p/w.go": "func W() (n int) { return f() }"},
		},
		"grouped names": {
			files: map[string]string{"p/f.go": "package p\n\nfunc f() (int, int, error) { return 1, 2, nil }\n", "p/w.go": "package p\n\nfunc W() (a, b int, err error) { return f() }\n"},
			fn:    "f", keep: []string{"int", "int"},
			want: map[string]string{"p/w.go": "func W() (a int, b int) { return f() }"},
		},
		"implementation of a three-result interface": {
			files: map[string]string{
				"p/f.go":     f3,
				"p/iface.go": "package p\n\ntype R interface{ Run() (int, string, error) }\n",
				"p/a.go":     "package p\n\ntype A struct{}\n\nfunc (A) Run() (int, string, error) { return f() }\n",
				"p/b.go":     "package p\n\ntype B struct{}\n\nfunc (B) Run() (int, string, error) { return 2, \"\", nil }\n",
			},
			fn: "f", keep: []string{"int", "string"},
			want: map[string]string{"p/iface.go": "Run() (int, string)", "p/a.go": "Run() (int, string) { return f() }", "p/b.go": "Run() (int, string) { return 2, \"\" }"},
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			dir, isErr, msg := removeOf(t, c.files, c.fn, "p/f.go", c.keep...)
			if isErr {
				t.Fatalf("refused: %s", msg)
			}

			for file, want := range c.want {
				assertFileContains(t, dir, file, want)
			}

			goVets(t, dir, "")
		})
	}
}

func TestAlwaysNilErrors_ForwarderWithAResultListAgreesWithRemoveReturn(t *testing.T) {
	files := map[string]string{
		"go.mod": "module example.com/nilerr\n\ngo 1.21\n",
		"a/a.go": "package a\n\nfunc G() (int, string, error) { return 1, \"\", nil }\n\nfunc W() (n int, s string, err error) { return G() }\n\nfunc Use() int {\n\tn, _, err := W()\n\tif err != nil {\n\t\treturn 0\n\t}\n\treturn n\n}\n",
	}
	dir := writeInlineWorkspace(t, files)

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	g := findAlwaysNil(t, detectAlwaysNil(t, sess), "G")
	wantNilFixable(t, g)

	if !g.Propagate {
		t.Errorf("G: propagate = false, want true")
	}

	changeSigOK(t, sess, map[string]any{
		"function_name": "G", "source_file": "a/a.go", "subcommand": "remove_return",
		"returns": []string{"int", "string"}, "propagate": true,
	})
	assertFileContains(t, dir, "a/a.go", "func W() (n int, s string) { return G() }")
	goVets(t, dir, "")
}

func TestChangeSignature_RemoveReturnInterfaceMethodForwardedUnderOneBuildConfiguration(t *testing.T) {
	for _, tags := range [][2]string{{"!tagx", "tagx"}, {"tagx", "!tagx"}} {
		t.Run("forwarder is "+tags[0], func(t *testing.T) {
			files := map[string]string{
				"p/f.go":     fwdF,
				"p/iface.go": "package p\n\ntype R interface{ Run() (int, error) }\n",
				"p/a.go":     "//go:build " + tags[0] + "\n\npackage p\n\ntype A struct{}\n\nfunc (A) Run() (int, error) { return f() }\n",
				"p/b.go":     "//go:build " + tags[1] + "\n\npackage p\n\ntype B struct{}\n\nfunc (B) Run() (int, error) { return 0, nil }\n",
				"p/use.go":   "package p\n\nfunc Use(r R) int {\n\tx, err := r.Run()\n\tif err != nil {\n\t\treturn 0\n\t}\n\treturn x\n}\n",
			}

			dir, isErr, msg := removeFwd(t, files, true)
			if isErr {
				t.Fatalf("refused: %s", msg)
			}

			assertFileContains(t, dir, "p/iface.go", "Run() int")
			assertFileContains(t, dir, "p/a.go", "func (A) Run() int { return f() }")
			assertFileContains(t, dir, "p/b.go", "func (B) Run() int { return 0 }")
			assertFileContains(t, dir, "p/use.go", "x := r.Run()")
			goVets(t, dir, "", "tagx")
		})
	}
}

func TestChangeSignature_RemoveReturnForwarderWithSourceAFoldDeletes(t *testing.T) {
	cases := map[string]struct {
		files map[string]string
		fn    string
		keep  []string
		want  []string
		omit  []string
	}{
		"return in a deleted check, forwarder with two results": {
			files: map[string]string{"p/f.go": fwdF, "p/w.go": "package p\n\nfunc W() (int, error) {\n\tx, err := f()\n\tif err != nil {\n\t\treturn 0, nil\n\t}\n\tprintln(x)\n\treturn f()\n}\n"},
			fn:    "f", keep: []string{"int"},
			want: []string{"func W() int {\n\tx := f()\n\tprintln(x)\n\treturn f()\n}"},
		},
		"return in a deleted check, forwarder with one result": {
			files: map[string]string{"p/f.go": "package p\n\nfunc f() error { return nil }\n", "p/w.go": "package p\n\nfunc W() error {\n\tif err := f(); err != nil {\n\t\treturn f()\n\t}\n\treturn nil\n}\n"},
			fn:    "f",
			want:  []string{"func W() {\n\tf()\n}"},
			omit:  []string{"err"},
		},
		"fold inside the forwarded call": {
			files: map[string]string{"p/f.go": "package p\n\nfunc f(cb func()) error { return nil }\n", "p/w.go": "package p\n\nfunc W() error {\n\treturn f(func() {\n\t\tif err := f(nil); err != nil {\n\t\t\tprintln(err)\n\t\t}\n\t})\n}\n"},
			fn:    "f",
			want:  []string{"func W() {\n\tf(func() {\n\t\tf(nil)\n\t})\n}"},
			omit:  []string{"err"},
		},
		"named function that calls itself and checks the error": {
			files: map[string]string{"p/f.go": "package p\n\nfunc f(n int) error {\n\tif err := f(n - 1); err != nil {\n\t\treturn err\n\t}\n\treturn nil\n}\n"},
			fn:    "f",
			want:  []string{"func f(n int) {\n\tf(n - 1)\n}"},
			omit:  []string{"err"},
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			dir, isErr, msg := removeOf(t, c.files, c.fn, "p/f.go", c.keep...)
			if isErr {
				t.Fatalf("refused: %s", msg)
			}

			for _, w := range c.want {
				found := false
				for file := range c.files {
					found = found || strings.Contains(fileText(t, dir, file), w)
				}

				if !found {
					t.Errorf("no file contains %q", w)
				}
			}

			for _, o := range c.omit {
				for file := range c.files {
					assertFileOmits(t, dir, file, o)
				}
			}

			goVets(t, dir, "")
		})
	}
}

func TestChangeSignature_RemoveReturnTreatsAParenthesisedCallAsAForward(t *testing.T) {
	t.Run("two results", func(t *testing.T) {
		files := map[string]string{"p/f.go": fwdF, "p/w.go": "package p\n\nfunc W() (int, error) { return (f()) }\n"}

		dir, isErr, msg := removeOf(t, files, "f", "p/f.go", "int")
		if isErr {
			t.Fatalf("refused: %s", msg)
		}

		assertFileContains(t, dir, "p/w.go", "func W() int { return (f()) }")
		goVets(t, dir, "")
	})

	t.Run("one result", func(t *testing.T) {
		files := map[string]string{"p/f.go": "package p\n\nfunc f() error { return nil }\n", "p/w.go": "package p\n\nfunc W(c bool) error {\n\tif c {\n\t\treturn (f())\n\t}\n\treturn (f())\n}\n"}

		dir, isErr, msg := removeOf(t, files, "f", "p/f.go")
		if isErr {
			t.Fatalf("refused: %s", msg)
		}

		assertFileContains(t, dir, "p/w.go", "func W(c bool) {\n\tif c {\n\t\tf()\n\t\treturn\n\t}\n\tf()\n}")
		goVets(t, dir, "")
	})
}

func TestChangeSignature_RemoveReturnRefusesAnImplementationThatLosesAnErrorInAnotherBuildConfiguration(t *testing.T) {
	files := map[string]string{
		"p/f.go":     fwdF,
		"p/x.go":     errXFile,
		"p/iface.go": "package p\n\ntype R interface{ Run() (int, error) }\n",
		"p/a.go":     "//go:build !tagx\n\npackage p\n\ntype A struct{}\n\nfunc (A) Run() (int, error) { return f() }\n",
		"p/b.go":     "//go:build tagx\n\npackage p\n\ntype B struct{}\n\nfunc (B) Run() (int, error) { return 0, errX }\n",
	}

	dir, isErr, msg := removeFwd(t, files, true)
	wantRefusedUnchanged(t, files, dir, isErr, msg, "b.go:", "error")
}
