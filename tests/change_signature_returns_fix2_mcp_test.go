package tests_test

import (
	"strings"
	"testing"

	"github.com/mamaar/gorefactor/tests/mcptest"
)

const tagType = "*struct{ B string `json:\"b\"` }"

func TestChangeSignature_RemoveReturnKeepsTheSourceOfTheKeptResults(t *testing.T) {
	cases := map[string]struct {
		files map[string]string
		fn    string
		file  string
		keep  []string
		want  map[string]string
	}{
		"struct tag": {
			files: map[string]string{"p/f.go": "package p\n\nfunc f() (" + tagType + ", error) { return nil, nil }\n"},
			fn:    "f", file: "p/f.go", keep: []string{tagType},
			want: map[string]string{"p/f.go": "B string `json:\"b\"`\n"},
		},
		"slice and generic argument": {
			files: map[string]string{"p/f.go": "package p\n\ntype G[T any] struct{}\n\nfunc f() ([]G[struct{ X int `json:\"x\"` }], error) { return nil, nil }\n"},
			fn:    "f", file: "p/f.go", keep: []string{"[]G[struct{ X int `json:\"x\"` }]"},
			want: map[string]string{"p/f.go": "X int `json:\"x\"`\n}] { return nil }"},
		},
		"named results": {
			files: map[string]string{"p/f.go": "package p\n\nfunc f() (v " + tagType + ", err error) { return nil, nil }\n"},
			fn:    "f", file: "p/f.go", keep: []string{tagType},
			want: map[string]string{"p/f.go": "B string `json:\"b\"`\n}) { return nil }"},
		},
		"grouped names": {
			files: map[string]string{"p/f.go": "package p\n\nfunc f() (a, b int, err error) { return 1, 2, nil }\n"},
			fn:    "f", file: "p/f.go", keep: []string{"int", "int"},
			want: map[string]string{"p/f.go": "func f() (a, b int) { return 1, 2 }"},
		},
		"removed name inside a group": {
			files: map[string]string{"p/f.go": "package p\n\nfunc f() (a, b int) { return 1, 2 }\n"},
			fn:    "f", file: "p/f.go", keep: []string{"int"},
			want: map[string]string{"p/f.go": "func f() (a int) { return 1 }"},
		},
		"comment between results": {
			files: map[string]string{"p/f.go": "package p\n\nfunc f() (\n\ta int, // count\n\t" + "b string, // label\n\terr error,\n) {\n\treturn 1, \"\", nil\n}\n"},
			fn:    "f", file: "p/f.go", keep: []string{"int", "string"},
			want: map[string]string{"p/f.go": "a int, // count\n\tb string, // label\n"},
		},
		"interface method and implementation": {
			files: map[string]string{
				"p/i.go": "package p\n\ntype R interface{ Run() (" + tagType + ", error) }\n",
				"p/a.go": "package p\n\ntype A struct{}\n\nfunc (A) Run() (" + tagType + ", error) { return nil, nil }\n",
			},
			fn: "R.Run", file: "p/i.go", keep: []string{tagType},
			want: map[string]string{"p/i.go": "B string `json:\"b\"`\n\t}\n}", "p/a.go": "B string `json:\"b\"`\n} { return nil }"},
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			dir := writeInlineWorkspace(t, c.files)

			sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
			defer sess.Close()

			res := changeSig(t, sess, returnArgs(c.fn, c.file, "remove_return", c.keep...))
			if res.IsError {
				t.Fatalf("refused: %s", errText(res))
			}

			for file, want := range c.want {
				assertFileContains(t, dir, file, want)
			}

			goVets(t, dir, "")
		})
	}
}

func TestChangeSignature_RemoveReturnOnlyRefusesNamesTheRewriteDoesNotKeep(t *testing.T) {
	works := map[string]struct {
		f    string
		keep []string
		want string
	}{
		"value in the dropped slot":          {"func f() (n int, err error) {\n\tn = 1\n\treturn n, err\n}\n", []string{"int"}, "func f() (n int) {\n\tn = 1\n\treturn n\n}"},
		"slot of a result that is not named": {"func f() (n int, s string) { return 1, s }\n", []string{"int"}, "func f() (n int) { return 1 }"},
		"target of a rewritten call":         {"func f(k int) (x int, err error) {\n\tx, err = f(k - 1)\n\treturn x, nil\n}\n", []string{"int"}, "x = f(k - 1)\n\treturn x\n}"},
		"source a fold deletes": {
			"func f(k int) (n int, err error) {\n\t_, e := f(k - 1)\n\tif e != nil {\n\t\terr = e\n\t\treturn 0, e\n\t}\n\treturn 1, nil\n}\n",
			[]string{"int"}, "func f(k int) (n int) {\n\t_ = f(k - 1)\n\treturn 1\n}",
		},
	}
	for name, c := range works {
		t.Run(name+" is removed", func(t *testing.T) {
			dir, isErr, msg := removeFwd(t, map[string]string{"p/f.go": "package p\n\n" + c.f}, false, c.keep...)
			if isErr {
				t.Fatalf("refused: %s", msg)
			}

			assertFileContains(t, dir, "p/f.go", c.want)
			goVets(t, dir, "")
		})
	}

	refused := map[string]string{
		"deferred write":                   "func f() (n int, err error) {\n\tdefer func() { err = nil }()\n\treturn 1, nil\n}\n",
		"read elsewhere":                   "func f() (n int, err error) {\n\tprintln(err)\n\treturn 1, nil\n}\n",
		"assignment that is then returned": "func f() (n int, err error) {\n\terr = g()\n\treturn n, err\n}\n\nfunc g() error { return nil }\n",
	}
	for name, f := range refused {
		t.Run(name+" is refused", func(t *testing.T) {
			files := map[string]string{"p/f.go": "package p\n\n" + f}
			dir, isErr, msg := removeFwd(t, files, false, "int")
			wantRefusedUnchanged(t, files, dir, isErr, msg, "f.go:", "err")
		})
	}
}

func TestChangeSignature_RemoveReturnFoldDirectlyBeforeTheFinalReturn(t *testing.T) {
	checks := map[string]string{
		"err != nil":                  "err := CALL\n\tif err != nil {\n\t\treturn err\n\t}\n\treturn nil\n}\n",
		"err != nil with a body":      "err := CALL\n\tif err != nil {\n\t\tprintln(1)\n\t}\n\treturn nil\n}\n",
		"init, err == nil":            "if err := CALL; err == nil {\n\t\tprintln(1)\n\t}\n\treturn nil\n}\n",
		"init, err != nil, else kept": "if err := CALL; err != nil {\n\t\tprintln(1)\n\t} else {\n\t\tprintln(2)\n\t}\n\treturn nil\n}\n",
		"init, err == nil, else":      "if err := CALL; err == nil {\n\t\tprintln(1)\n\t} else {\n\t\tprintln(2)\n\t}\n\treturn nil\n}\n",
	}
	heads := map[string]struct{ head, call, file string }{
		"named function": {"package p\n\nfunc f(n int) error {\n\t", "f(n - 1)", ""},
		"forwarder":      {"package p\n\nfunc W(c bool) error {\n\tif c {\n\t\treturn f()\n\t}\n\t", "f()", "func f() error { return nil }\n"},
	}

	for hn, h := range heads {
		for cn, body := range checks {
			t.Run(hn+" "+cn, func(t *testing.T) {
				files := map[string]string{"p/f.go": "package p\n\nfunc f2() {}\n", "p/w.go": h.head + strings.ReplaceAll(body, "CALL", h.call)}
				if h.file != "" {
					files["p/f.go"] = "package p\n\n" + h.file
				} else {
					files = map[string]string{"p/f.go": h.head + strings.ReplaceAll(body, "CALL", h.call)}
				}

				dir := writeInlineWorkspace(t, files)

				sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
				defer sess.Close()

				args := returnArgs("f", "p/f.go", "remove_return")
				args["propagate"] = true

				res := changeSig(t, sess, args)
				if res.IsError {
					t.Fatalf("refused: %s", errText(res))
				}

				goVets(t, dir, "")
			})
		}
	}
}

func TestChangeSignature_RemoveReturnRefusesAConcreteErrorAssignedToAnInterfaceVariable(t *testing.T) {
	files := map[string]string{
		"p/f.go": "package p\n\ntype E struct{}\n\nfunc (*E) Error() string { return \"\" }\n\nfunc f() (int, *E) { return 1, nil }\n\nfunc g() (int, error) { return 1, nil }\n",
		"p/u.go": "package p\n\nfunc Use() int {\n\ta, err := g()\n\tif err != nil {\n\t\treturn 0\n\t}\n\tb, err := f()\n\tif err != nil {\n\t\treturn 0\n\t}\n\treturn a + b\n}\n",
	}

	dir, isErr, msg := removeFwd(t, files, false, "int")
	wantRefusedUnchanged(t, files, dir, isErr, msg, "u.go:9", "interface")
}

func TestAlwaysNilErrors_ForwarderThatLosesAnErrorInAnotherBuildConfigurationIsNotFixable(t *testing.T) {
	files := map[string]string{
		"a/g.go":   "package a\n\nimport \"errors\"\n\nvar errX = errors.New(\"x\")\n\nfunc G() (int, error) { return 1, nil }\n",
		"a/w_a.go": "//go:build !tagx\n\npackage a\n\nfunc W() (int, error) { return G() }\n",
		"a/w_b.go": "//go:build tagx\n\npackage a\n\nfunc W() (int, error) { return 0, errX }\n",
		"a/use.go": "package a\n\nfunc Use() int {\n\tx, err := W()\n\tif err != nil {\n\t\treturn 0\n\t}\n\treturn x\n}\n",
	}

	out := callAlwaysNilErrors(t, files)
	g := findAlwaysNil(t, out, "G")

	if g.Fixable || g.Propagate || !strings.Contains(g.Reason, "w_b.go") {
		t.Errorf("G: fixable=%v propagate=%v reason=%q, want a refusal naming w_b.go", g.Fixable, g.Propagate, g.Reason)
	}
}

func TestChangeSignature_RemoveReturnForwardersSplitByBuildTag(t *testing.T) {
	const tagged = "//go:build %s\n\npackage p\n\n"

	t.Run("callee and forwarder both declared per tag, whatever the forwarder is named", func(t *testing.T) {
		for _, name := range []string{"z", "W", "A"} {
			for _, tags := range [][2]string{{"tagx", "!tagx"}, {"!tagx", "tagx"}} {
				t.Run(name+" "+tags[0], func(t *testing.T) {
					files := map[string]string{
						"p/f_a.go": strings.Replace(tagged, "%s", tags[0], 1) + "func f() (int, error) { return 1, nil }\n\nfunc " + name + "() (int, error) { return f() }\n",
						"p/f_b.go": strings.Replace(tagged, "%s", tags[1], 1) + "func f() (int, error) { return 2, nil }\n\nfunc " + name + "() (int, error) { return f() }\n",
						"p/use.go": "package p\n\nfunc Use() int {\n\tx, err := " + name + "()\n\tif err != nil {\n\t\treturn 0\n\t}\n\treturn x\n}\n",
					}

					dir, isErr, msg := removeOf(t, files, "f", "p/f_a.go", "int")
					if isErr {
						t.Fatalf("refused: %s", msg)
					}

					assertFileContains(t, dir, "p/f_a.go", "func "+name+"() int { return f() }")
					assertFileContains(t, dir, "p/f_b.go", "func "+name+"() int { return f() }")
					assertFileContains(t, dir, "p/use.go", "x := "+name+"()")
					goVets(t, dir, "", "tagx")
				})
			}
		}
	})

	t.Run("forwarded result type differs from the forwarder's under another tag", func(t *testing.T) {
		files := map[string]string{
			"a/a.go":   "package a\n\ntype T struct{}\n\nfunc F() (T, error) { return T{}, nil }\n",
			"b/w_a.go": "//go:build !tagx\n\npackage b\n\nimport \"example.com/threadmcp/a\"\n\nfunc W() (a.T, error) { return a.F() }\n",
			"b/w_b.go": "//go:build tagx\n\npackage b\n\nimport \"example.com/threadmcp/a\"\n\nfunc W() (a.T, error) { return a.T{}, nil }\n",
			"b/use.go": "package b\n\nfunc Use() {\n\t_, err := W()\n\tif err != nil {\n\t\tprintln(1)\n\t}\n}\n",
		}

		dir := writeInlineWorkspace(t, files)

		sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
		defer sess.Close()

		args := returnArgs("F", "a/a.go", "remove_return", "T")
		args["propagate"] = true

		res := changeSig(t, sess, args)
		if res.IsError {
			t.Fatalf("refused: %s", errText(res))
		}

		assertFileContains(t, dir, "b/w_a.go", "func W() a.T { return a.F() }")
		assertFileContains(t, dir, "b/w_b.go", "func W() a.T { return a.T{} }")
		goVets(t, dir, "", "tagx")
	})

	t.Run("the named function forwards too and keeps its own rules", func(t *testing.T) {
		files := map[string]string{
			"p/g.go":   "package p\n\nimport \"errors\"\n\nvar errX = errors.New(\"x\")\n",
			"p/f_a.go": "//go:build !tagx\n\npackage p\n\nfunc f() (int, error) { return 1, nil }\n\nfunc W() (int, error) { return f() }\n",
			"p/f_b.go": "//go:build tagx\n\npackage p\n\nfunc f() (int, error) {\n\tif c {\n\t\treturn 0, errX\n\t}\n\treturn W()\n}\n\nvar c bool\n\nfunc W() (int, error) { return f() }\n",
			"p/use.go": "package p\n\nfunc Use() int {\n\tx, err := f()\n\tif err != nil {\n\t\treturn 0\n\t}\n\treturn x\n}\n",
		}

		dir, isErr, msg := removeOf(t, files, "f", "p/f_a.go", "int")
		if isErr {
			t.Fatalf("refused: %s", msg)
		}

		assertFileContains(t, dir, "p/f_b.go", "func f() int {\n\tif c {\n\t\treturn 0\n\t}\n\treturn W()\n}")
		goVets(t, dir, "", "tagx")
	})
}
