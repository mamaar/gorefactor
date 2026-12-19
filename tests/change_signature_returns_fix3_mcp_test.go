package tests_test

import (
	"testing"
)

func tagged(tag, body string) string { return "//go:build " + tag + "\n\npackage p\n\n" + body }

func TestChangeSignature_RemoveReturnPlansForwardersWhateverTheyAreNamed(t *testing.T) {
	// W forwards f under !tagx and returns 3, nil under tagx; outer forwards W.
	for _, names := range [][2]string{{"A", "Z"}, {"Z", "A"}} {
		for _, tags := range [][2]string{{"!tagx", "tagx"}, {"tagx", "!tagx"}} {
			outer, inner := names[0], names[1]

			t.Run(outer+" forwards "+inner+" "+tags[0], func(t *testing.T) {
				files := map[string]string{
					"p/f.go":   "package p\n\nfunc f() (int, error) { return 1, nil }\n",
					"p/w_a.go": tagged(tags[0], "func "+inner+"() (int, error) { return f() }\n"),
					"p/w_b.go": tagged(tags[1], "func "+inner+"() (int, error) { return 3, nil }\n"),
					"p/o.go":   "package p\n\nfunc " + outer + "() (int, error) { return " + inner + "() }\n",
					"p/use.go": "package p\n\nfunc Use() int {\n\tx, err := " + outer + "()\n\tif err != nil {\n\t\treturn 0\n\t}\n\treturn x\n}\n",
				}

				dir, isErr, msg := removeOf(t, files, "f", "p/f.go", "int")
				if isErr {
					t.Fatalf("refused: %s", msg)
				}

				assertFileContains(t, dir, "p/o.go", "func "+outer+"() int { return "+inner+"() }")
				assertFileContains(t, dir, "p/w_b.go", "func "+inner+"() int { return 3 }")
				assertFileContains(t, dir, "p/use.go", "x := "+outer+"()")
				goVets(t, dir, "", "tagx")
			})
		}
	}

	t.Run("chain across packages", func(t *testing.T) {
		for _, pkgs := range [][2]string{{"a", "b"}, {"b", "a"}} {
			outer, inner := pkgs[0], pkgs[1]
			files := map[string]string{
				"c/f.go":          "package c\n\nfunc F() (int, error) { return 1, nil }\n",
				inner + "/w_a.go": "//go:build !tagx\n\npackage " + inner + "\n\nimport \"example.com/threadmcp/c\"\n\nfunc W() (int, error) { return c.F() }\n",
				inner + "/w_b.go": "//go:build tagx\n\npackage " + inner + "\n\nfunc W() (int, error) { return 3, nil }\n",
				outer + "/o.go":   "package " + outer + "\n\nimport \"example.com/threadmcp/" + inner + "\"\n\nfunc O() (int, error) { return " + inner + ".W() }\n",
				outer + "/use.go": "package " + outer + "\n\nfunc Use() int {\n\tx, err := O()\n\tif err != nil {\n\t\treturn 0\n\t}\n\treturn x\n}\n",
			}

			dir, isErr, msg := removeOf(t, files, "F", "c/f.go", "int")
			if isErr {
				t.Fatalf("%s forwards %s refused: %s", outer, inner, msg)
			}

			assertFileContains(t, dir, outer+"/o.go", "func O() int { return "+inner+".W() }")
			goVets(t, dir, "", "tagx")
		}
	})

	t.Run("the named function forwards under another tag and returns an error there", func(t *testing.T) {
		for _, tags := range [][2]string{{"!tagx", "tagx"}, {"tagx", "!tagx"}} {
			files := map[string]string{
				"p/g.go":   "package p\n\nimport \"errors\"\n\nvar errX = errors.New(\"x\")\n\nvar q bool\n",
				"p/f_a.go": tagged(tags[0], "func f() (int, error) { return 1, nil }\n\nfunc W() (int, error) { return f() }\n"),
				"p/f_b.go": tagged(tags[1], "func f() (int, error) {\n\tif q {\n\t\treturn 0, errX\n\t}\n\treturn W()\n}\n\nfunc W() (int, error) { return 3, nil }\n"),
				"p/use.go": "package p\n\nfunc Use() int {\n\tx, err := f()\n\tif err != nil {\n\t\treturn 0\n\t}\n\treturn x\n}\n",
			}

			dir, isErr, msg := removeOf(t, files, "f", "p/f_a.go", "int")
			if isErr {
				t.Fatalf("%s refused: %s", tags[0], msg)
			}

			assertFileContains(t, dir, "p/f_b.go", "func f() int {\n\tif q {\n\t\treturn 0\n\t}\n\treturn W()\n}")
			assertFileContains(t, dir, "p/f_b.go", "func W() int { return 3 }")
			goVets(t, dir, "", "tagx")
		}
	})

	t.Run("a forwarder under another tag that returns a real error is still refused", func(t *testing.T) {
		files := map[string]string{
			"p/g.go":   "package p\n\nimport \"errors\"\n\nvar errX = errors.New(\"x\")\n",
			"p/f.go":   "package p\n\nfunc f() (int, error) { return 1, nil }\n",
			"p/w_a.go": tagged("!tagx", "func Z() (int, error) { return f() }\n\nfunc A() (int, error) { return Z() }\n"),
			"p/w_b.go": tagged("tagx", "func Z() (int, error) { return 0, errX }\n\nfunc A() (int, error) { return Z() }\n"),
		}

		dir, isErr, msg := removeOf(t, files, "f", "p/f.go", "int")
		wantRefusedUnchanged(t, files, dir, isErr, msg, "w_b.go:", "error")
	})
}

func TestAlwaysNilErrors_FunctionDeclaredPerTagIsFixableWithPropagateWhereverTheForwarderIs(t *testing.T) {
	files := map[string]string{
		"p/f.go":   tagged("!tagx", "func f() (int, error) { return 1, nil }\n\nfunc W() (int, error) { return f() }\n"),
		"p/f2.go":  tagged("tagx", "func f() (int, error) { return 2, nil }\n"),
		"p/use.go": "package p\n\nfunc Use() int {\n\tx, err := W()\n\tif err != nil {\n\t\treturn 0\n\t}\n\treturn x\n}\n",
	}

	out := callAlwaysNilErrors(t, files)

	for _, file := range []string{"p/f.go", "p/f2.go"} {
		f := findAlwaysNilIn(t, out, "f", file)
		if !f.Fixable || !f.Propagate {
			t.Errorf("f in %s: fixable=%v propagate=%v reason=%q, want fixable with propagate", file, f.Fixable, f.Propagate, f.Reason)
		}
	}
}

const redefineHelpers = "\ntype E struct{}\n\nfunc (*E) Error() string { return \"\" }\n\nfunc h() (int, error) { return 1, nil }\n\nfunc hE() (int, *E) { return 1, nil }\n\nfunc g() error { return nil }\n"

func TestChangeSignature_RemoveReturnLetsAColonEqualsDeclareTheNameOfTheRemovedResult(t *testing.T) {
	works := map[string]struct {
		f, fn string
		keep  []string
		want  string
	}{
		"error of a call": {
			"func f() (n int, err error) {\n\tx, err := h()\n\tif err != nil {\n\t\treturn 0, nil\n\t}\n\treturn x, nil\n}\n", "f",
			[]string{"int"}, "func f() (n int) {\n\tx, err := h()\n\tif err != nil {\n\t\treturn 0\n\t}\n\treturn x\n}",
		},
		"comma ok": {
			"func f(m map[int]int) (n int, ok bool) {\n\tv, ok := m[1]\n\tif !ok {\n\t\treturn 0, false\n\t}\n\treturn v, true\n}\n", "f",
			[]string{"int"}, "func f(m map[int]int) (n int) {\n\tv, ok := m[1]\n\tif !ok {\n\t\treturn 0\n\t}\n\treturn v\n}",
		},
		"the only result": {
			"func f() (err error) {\n\tx, err := h()\n\tif err != nil {\n\t\tprintln(x)\n\t}\n\treturn nil\n}\n", "f",
			nil, "func f() {\n\tx, err := h()\n\tif err != nil {\n\t\tprintln(x)\n\t}\n}",
		},
		"method": {
			"type T struct{}\n\nfunc (T) f() (n int, err error) {\n\tx, err := h()\n\tif err != nil {\n\t\treturn 0, nil\n\t}\n\treturn x, nil\n}\n", "T.f",
			[]string{"int"}, "func (T) f() (n int) {",
		},
		"closed after": {
			"func f() (n int, err error) {\n\tw, err := open()\n\tif err != nil {\n\t\treturn 0, nil\n\t}\n\tdefer w.Close()\n\treturn 1, nil\n}\n\ntype W struct{}\n\nfunc (W) Close() {}\n\nfunc open() (W, error) { return W{}, nil }\n", "f",
			[]string{"int"}, "func f() (n int) {\n\tw, err := open()",
		},
		"written again later": {
			"func f() (n int, err error) {\n\tx, err := h()\n\tif err != nil {\n\t\treturn 0, nil\n\t}\n\terr = g()\n\tif err != nil {\n\t\tprintln(x)\n\t}\n\treturn 1, nil\n}\n", "f",
			[]string{"int"}, "func f() (n int) {",
		},
	}
	for name, c := range works {
		t.Run(name+" is removed", func(t *testing.T) {
			files := map[string]string{"p/f.go": "package p\n" + redefineHelpers + "\n" + c.f}

			dir, isErr, msg := removeOf(t, files, c.fn, "p/f.go", c.keep...)
			if isErr {
				t.Fatalf("refused: %s", msg)
			}

			assertFileContains(t, dir, "p/f.go", c.want)
			goVets(t, dir, "")
		})
	}

	t.Run("a forwarder is changed", func(t *testing.T) {
		files := map[string]string{
			"p/f.go": "package p\n\nfunc f() (int, error) { return 1, nil }\n",
			"p/w.go": "package p\n" + redefineHelpers + "\nfunc W() (n int, err error) {\n\tx, err := h()\n\tif err != nil {\n\t\treturn 0, nil\n\t}\n\tprintln(x)\n\treturn f()\n}\n",
		}

		dir, isErr, msg := removeOf(t, files, "f", "p/f.go", "int")
		if isErr {
			t.Fatalf("refused: %s", msg)
		}

		assertFileContains(t, dir, "p/w.go", "func W() (n int) {\n\tx, err := h()")
		goVets(t, dir, "")
	})

	refused := map[string]string{
		"a deferred write above it":        "func f() (n int, err error) {\n\tdefer func() { err = nil }()\n\tx, err := h()\n\tif err != nil {\n\t\treturn 0, nil\n\t}\n\treturn x, nil\n}\n",
		"a read above it":                  "func f() (n int, err error) {\n\tprintln(err)\n\tx, err := h()\n\tif err != nil {\n\t\treturn 0, nil\n\t}\n\treturn x, nil\n}\n",
		"a plain write above it":           "func f() (n int, err error) {\n\terr = g()\n\tx, err := h()\n\tif err != nil {\n\t\treturn 0, nil\n\t}\n\treturn x, nil\n}\n",
		"a read in its own right side":     "func f() (n int, err error) {\n\tx, err := h2(err)\n\tif err != nil {\n\t\treturn 0, nil\n\t}\n\treturn x, nil\n}\n\nfunc h2(error) (int, error) { return 1, nil }\n",
		"a concrete type for the variable": "func f() (n int, err error) {\n\tx, err := hE()\n\tif err != nil {\n\t\treturn 0, nil\n\t}\n\treturn x, nil\n}\n",
		"a deferred write below it":        "func f() (n int, err error) {\n\tx, err := h()\n\tdefer func() { err = nil }()\n\treturn x, nil\n}\n",
		"a deferred read below it":         "func f() (n int, err error) {\n\tx, err := h()\n\tdefer func() { println(err) }()\n\treturn x, nil\n}\n",
	}
	for name, f := range refused {
		t.Run(name+" is refused", func(t *testing.T) {
			files := map[string]string{"p/f.go": "package p\n" + redefineHelpers + "\n" + f}
			dir, isErr, msg := removeOf(t, files, "f", "p/f.go", "int")
			wantRefusedUnchanged(t, files, dir, isErr, msg, "f.go:", "err")
		})
	}

	t.Run("a forwarder that returns the redeclared error is refused", func(t *testing.T) {
		files := map[string]string{
			"p/f.go": "package p\n\nfunc f() (int, error) { return 1, nil }\n",
			"p/w.go": "package p\n" + redefineHelpers + "\nfunc W() (n int, err error) {\n\tx, err := h()\n\tif err != nil {\n\t\treturn 0, err\n\t}\n\tprintln(x)\n\treturn f()\n}\n",
		}

		dir, isErr, msg := removeOf(t, files, "f", "p/f.go", "int")
		wantRefusedUnchanged(t, files, dir, isErr, msg, "w.go:", "error")
	})
}
