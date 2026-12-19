package tests_test

import "testing"

const addrHelpers = "\ntype W struct{}\n\nfunc (W) Close() error { return nil }\n\nfunc open() (W, error) { return W{}, nil }\n\nfunc closeWith(w W, err *error) { *err = w.Close() }\n\nfunc process(W) error { return nil }\n\nvar errX error\n"

func TestChangeSignature_RemoveReturnRefusesAResultWhoseAddressIsTakenAfterTheRedeclaration(t *testing.T) {
	refused := map[string]string{
		"an address passed to a deferred call": "func run() (err error) {\n\tw, err := open()\n\tif err != nil {\n\t\treturn nil\n\t}\n\tdefer closeWith(w, &err)\n\treturn process(w)\n}\n",
		"a pointer a closure writes through":   "func run() (err error) {\n\tw, err := open()\n\tif err != nil {\n\t\treturn nil\n\t}\n\tp := &err\n\tdefer func() { *p = errX }()\n\treturn process(w)\n}\n",
		"a parenthesised address":              "func run() (err error) {\n\tw, err := open()\n\tif err != nil {\n\t\treturn nil\n\t}\n\tdefer closeWith(w, &(err))\n\treturn process(w)\n}\n",
	}
	for name, run := range refused {
		t.Run(name+" is refused, as a forwarder", func(t *testing.T) {
			files := map[string]string{"p/f.go": "package p\n" + addrHelpers + "\n" + run}

			dir, isErr, msg := removeOf(t, files, "process", "p/f.go")
			wantRefusedUnchanged(t, files, dir, isErr, msg, "f.go:", "err", "address")
		})
	}

	t.Run("an address in the function named in the request is refused", func(t *testing.T) {
		files := map[string]string{"p/f.go": "package p\n" + addrHelpers + "\nfunc run() (n int, err error) {\n\tw, err := open()\n\tif err != nil {\n\t\treturn 0, nil\n\t}\n\tdefer closeWith(w, &err)\n\treturn 1, nil\n}\n"}

		dir, isErr, msg := removeOf(t, files, "run", "p/f.go", "int")
		wantRefusedUnchanged(t, files, dir, isErr, msg, "f.go:", "err", "address")
	})

	t.Run("a pointer-receiver method call on the result is refused", func(t *testing.T) {
		files := map[string]string{"p/f.go": "package p\n\ntype S struct{ n int }\n\nfunc (s *S) Set() { s.n = 1 }\n\nfunc mk() (int, S) { return 1, S{} }\n\nfunc f() (n int, s S) {\n\tx, s := mk()\n\ts.Set()\n\treturn x, S{}\n}\n"}

		dir, isErr, msg := removeOf(t, files, "f", "p/f.go", "int")
		wantRefusedUnchanged(t, files, dir, isErr, msg, "f.go:", "address")
	})

	t.Run("the address of another variable of the same name is applied", func(t *testing.T) {
		files := map[string]string{"p/f.go": "package p\n" + redefineHelpers + "\nfunc f() (n int, err error) {\n\tx, err := h()\n\tif err != nil {\n\t\treturn 0, nil\n\t}\n\t{\n\t\terr := g()\n\t\tp := &err\n\t\t_ = p\n\t}\n\treturn x, nil\n}\n"}

		dir, isErr, msg := removeOf(t, files, "f", "p/f.go", "int")
		if isErr {
			t.Fatalf("refused: %s", msg)
		}

		assertFileContains(t, dir, "p/f.go", "func f() (n int) {")
		goVets(t, dir, "")
	})
}

func TestAlwaysNilErrors_ResultWhoseAddressIsTakenInAForwarderIsNotFixable(t *testing.T) {
	files := map[string]string{"p/f.go": "package p\n" + addrHelpers + "\nfunc run() (err error) {\n\tw, err := open()\n\tif err != nil {\n\t\treturn nil\n\t}\n\tdefer closeWith(w, &err)\n\treturn process(w)\n}\n"}

	f := findAlwaysNilIn(t, callAlwaysNilErrors(t, files), "process", "p/f.go")
	if f.Fixable {
		t.Errorf("process fixable with propagate=%v, want a refusal", f.Propagate)
	}
}

func TestAlwaysNilErrors_ForwarderThatReturnsARealErrorWhereTheFunctionIsNotDeclaredIsNotFixable(t *testing.T) {
	files := map[string]string{
		"p/f.go":   tagged("tagx", "func f() (int, error) { return 1, nil }\n\nfunc W() (int, error) { return f() }\n"),
		"p/o.go":   tagged("!tagx", "func W() (int, error) { return 0, errX }\n"),
		"p/x.go":   errXFile,
		"p/use.go": useW,
	}

	f := findAlwaysNilIn(t, callAlwaysNilErrors(t, files), "f", "p/f.go")
	if f.Fixable {
		t.Errorf("f fixable with propagate=%v, want a refusal naming W", f.Propagate)
	}

	dir, isErr, msg := removeOf(t, files, "f", "p/f.go", "int")
	wantRefusedUnchanged(t, files, dir, isErr, msg, "o.go:", "error")
}

func TestChangeSignature_RemoveReturnGivesTheDeclaredVariableTheTypeOfAnUntypedConstant(t *testing.T) {
	const pre = "package p\n\nconst half = 1.5\n\nconst one = 1\n\ntype B bool\n\n"

	works := map[string]string{
		"a float literal":             "func f() (k int, ratio float64) {\n\tk, ratio, step := 1, 1.5, 2\n\tprintln(step, ratio)\n\treturn k, 0\n}\n",
		"a float constant":            "func f() (k int, ratio float64) {\n\tk, ratio, step := 1, half, 2\n\tprintln(step, ratio)\n\treturn k, 0\n}\n",
		"a typed conversion":          "func f() (k int, ratio float64) {\n\tk, ratio, step := 1, float64(1), 2\n\tprintln(step, ratio)\n\treturn k, 0\n}\n",
		"an untyped constant product": "func f() (k int, ratio float64) {\n\tk, ratio, step := 1, half*2, 2\n\tprintln(step, ratio)\n\treturn k, 0\n}\n",
	}
	for name, f := range works {
		t.Run(name+" keeps the type and is removed", func(t *testing.T) {
			dir, isErr, msg := removeOf(t, map[string]string{"p/f.go": pre + f}, "f", "p/f.go", "int")
			if isErr {
				t.Fatalf("refused: %s", msg)
			}

			assertFileContains(t, dir, "p/f.go", "func f() (k int) {")
			goVets(t, dir, "")
		})
	}

	refused := map[string]string{
		"an int literal":          "func f() (k int, ratio float64) {\n\tk, ratio, step := 1, 1, 2\n\tprintln(step, ratio/2)\n\treturn k, 0\n}\n",
		"an int constant":         "func f() (k int, ratio float64) {\n\tk, ratio, step := 1, one, 2\n\tprintln(step, ratio/2)\n\treturn k, 0\n}\n",
		"an int constant sum":     "func f() (k int, ratio float64) {\n\tk, ratio, step := 1, one+1, 2\n\tprintln(step, ratio/2)\n\treturn k, 0\n}\n",
		"a rune literal":          "func f() (k int, r float64) {\n\tk, r, step := 1, 'a', 2\n\tprintln(step, r/2)\n\treturn k, 0\n}\n",
		"a comparison of values":  "func f(a, b int) (k int, ok B) {\n\tk, ok, step := 1, a < b, 2\n\tprintln(step, ok)\n\treturn k, false\n}\n",
		"an untyped builtin call": "func f() (k int, ratio float64) {\n\tk, ratio, step := 1, min(1, 2), 2\n\tprintln(step, ratio/2)\n\treturn k, 0\n}\n",
	}
	for name, f := range refused {
		t.Run(name+" is refused", func(t *testing.T) {
			files := map[string]string{"p/f.go": pre + f}
			dir, isErr, msg := removeOf(t, files, "f", "p/f.go", "int")
			wantRefusedUnchanged(t, files, dir, isErr, msg, "f.go:")
		})
	}
}

func TestChangeSignature_RemoveReturnTakesTheNextColonEqualsWhenTheFirstLosesTheVariable(t *testing.T) {
	const pre = "package p\n" + redefineHelpers + "\nvar err error\n\n"

	t.Run("a call that loses the name does not redeclare it", func(t *testing.T) {
		for name, f := range map[string]string{
			"named result":   "func f(n int) (x int, err error) {\n\ty, err := f(n - 1)\n\terr = g()\n\treturn y, nil\n}\n",
			"checked first":  "func f(n int) (x int, err error) {\n\ty, err := f(n - 1)\n\tif err != nil {\n\t\treturn 0, nil\n\t}\n\terr = g()\n\tprintln(err == nil)\n\treturn y, nil\n}\n",
			"a forwarder":    "func W(n int) (x int, err error) {\n\ty, err := f(n)\n\terr = g()\n\tprintln(y)\n\treturn f(n)\n}\n\nfunc f(n int) (int, error) { return n, nil }\n",
			"read after use": "func f(n int) (x int, err error) {\n\ty, err := f(n - 1)\n\tprintln(err == nil)\n\treturn y, nil\n}\n",
		} {
			t.Run(name, func(t *testing.T) {
				files := map[string]string{"p/f.go": pre + f}

				dir, isErr, msg := removeOf(t, files, "f", "p/f.go", "int")
				wantRefusedUnchanged(t, files, dir, isErr, msg, "f.go:", "err")
			})
		}
	})
}

func TestAlwaysNilErrors_InterfaceMethodsThatReturnAnErrorUnderAnotherConfigurationAreNotFixable(t *testing.T) {
	files := map[string]string{
		"p/r.go": "package p\n\ntype R interface{ Run() error }\n\nfunc Use(r R) {\n\terr := r.Run()\n\tif err != nil {\n\t\tprintln(1)\n\t}\n}\n",
		"p/a.go": tagged("tagx", "type A struct{}\n\nfunc (A) Run() error { return nil }\n\nvar _ R = A{}\n"),
		"p/b.go": tagged("!tagx", "type B struct{}\n\nfunc (B) Run() error { return errX }\n\nvar _ R = B{}\n"),
		"p/x.go": errXFile,
	}

	f := findAlwaysNilIn(t, callAlwaysNilErrors(t, files), "A.Run", "p/a.go")
	if f.Fixable {
		t.Errorf("A.Run fixable with propagate=%v, want a refusal naming B.Run", f.Propagate)
	}
}

func TestAlwaysNilErrors_InterfaceMethodsThatAllReturnNilUnderEachConfigurationAreFixable(t *testing.T) {
	// B.Run returns an error but B does not satisfy R, so it changes with nothing.
	for name, b := range map[string]struct{ body, extra string }{
		"B returns nil too":               {"return nil", "func (B) Name() string { return \"\" }\n\nvar _ R = B{}\n"},
		"B is not an implementation of R": {"return errX", ""},
	} {
		t.Run(name, func(t *testing.T) {
			files := map[string]string{
				"p/r.go": "package p\n\ntype R interface {\n\tRun() error\n\tName() string\n}\n\nfunc Use(r R) {\n\terr := r.Run()\n\tif err != nil {\n\t\tprintln(1)\n\t}\n}\n",
				"p/a.go": tagged("tagx", "type A struct{}\n\nfunc (A) Run() error { return nil }\n\nfunc (A) Name() string { return \"\" }\n\nvar _ R = A{}\n"),
				"p/b.go": tagged("!tagx", "type B struct{}\n\nfunc (B) Run() error { "+b.body+" }\n\n"+b.extra),
				"p/x.go": errXFile,
			}

			f := findAlwaysNilIn(t, callAlwaysNilErrors(t, files), "A.Run", "p/a.go")
			if !f.Fixable {
				t.Errorf("A.Run not fixable: %s", f.Reason)
			}
		})
	}
}

func TestAlwaysNilErrors_FunctionDeclaredUnderOneConfigurationIsFixableWhenNothingElseDiffers(t *testing.T) {
	files := map[string]string{
		"p/f.go":   tagged("tagx", "func f() (int, error) { return 1, nil }\n\nfunc W() (int, error) { return f() }\n"),
		"p/use.go": tagged("tagx", "func Use() int {\n\tx, err := W()\n\tif err != nil {\n\t\treturn 0\n\t}\n\treturn x\n}\n"),
		"p/o.go":   tagged("!tagx", "func Other() int { return 1 }\n"),
	}

	f := findAlwaysNilIn(t, callAlwaysNilErrors(t, files), "f", "p/f.go")
	if !f.Fixable || !f.Propagate {
		t.Errorf("f fixable=%v propagate=%v reason=%q, want fixable with propagate", f.Fixable, f.Propagate, f.Reason)
	}
}

// settledSets are workspaces whose set of changing declarations is only complete
// when every build configuration has been looked at; the result must not depend
// on which configuration forwards.
func settledSets() map[string]func(forward, other string) (files map[string]string, want map[string]string) {
	use := "package p\n\nfunc Use() int {\n\tx, err := f(1)\n\tif err != nil {\n\t\treturn 0\n\t}\n\treturn x\n}\n"

	return map[string]func(string, string) (map[string]string, map[string]string){
		"the named function returns W's call": func(forward, other string) (map[string]string, map[string]string) {
			return map[string]string{
					"p/f.go":   "package p\n\nfunc f(n int) (int, error) {\n\tif n == 0 {\n\t\treturn 0, nil\n\t}\n\treturn W(n - 1)\n}\n",
					"p/w_a.go": tagged(forward, "func W(n int) (int, error) { return f(n) }\n"),
					"p/w_b.go": tagged(other, "func W(n int) (int, error) { return 3, nil }\n"),
					"p/use.go": use,
				}, map[string]string{
					"p/f.go":   "return W(n - 1)",
					"p/w_b.go": "func W(n int) int { return 3 }",
				}
		},
		"a shared function returns W's call and f's": func(forward, other string) (map[string]string, map[string]string) {
			return map[string]string{
					"p/f.go":   "package p\n\nfunc f(n int) (int, error) { return n, nil }\n\nvar c bool\n\nfunc A(n int) (int, error) {\n\tif c {\n\t\treturn W(n)\n\t}\n\treturn f(n)\n}\n",
					"p/w_a.go": tagged(forward, "func W(n int) (int, error) { return f(n) }\n"),
					"p/w_b.go": tagged(other, "func W(n int) (int, error) { return 3, nil }\n"),
					"p/use.go": use,
				}, map[string]string{
					"p/f.go":   "func A(n int) int {",
					"p/w_b.go": "func W(n int) int { return 3 }",
				}
		},
		"the forwarder of W is an interface method": func(forward, other string) (map[string]string, map[string]string) {
			return map[string]string{
					"p/f.go":   "package p\n\nfunc f(n int) (int, error) { return n, nil }\n\ntype R interface{ Run() (int, error) }\n\ntype T struct{}\n\nfunc (T) Run() (int, error) { return W(1) }\n\ntype U struct{}\n\nfunc (U) Run() (int, error) { return 2, nil }\n\nvar _, _ = R(T{}), R(U{})\n",
					"p/w_a.go": tagged(forward, "func W(n int) (int, error) { return f(n) }\n"),
					"p/w_b.go": tagged(other, "func W(n int) (int, error) { return 3, nil }\n"),
					"p/use.go": use,
				}, map[string]string{
					"p/f.go":   "Run() int",
					"p/w_b.go": "func W(n int) int { return 3 }",
				}
		},
	}
}

func TestChangeSignature_RemoveReturnFindsEveryChangingDeclarationBeforePlanningAnyBody(t *testing.T) {
	for name, build := range settledSets() {
		for _, tags := range [][2]string{{"!tagx", "tagx"}, {"tagx", "!tagx"}} {
			t.Run(name+" "+tags[0], func(t *testing.T) {
				files, want := build(tags[0], tags[1])

				dir, isErr, msg := removeOf(t, files, "f", "p/f.go", "int")
				if isErr {
					t.Fatalf("refused: %s", msg)
				}

				for file, text := range want {
					assertFileContains(t, dir, file, text)
				}

				goVets(t, dir, "", "tagx")
			})
		}
	}
}

func TestAlwaysNilErrors_AgreesWithRemoveReturnWhateverConfigurationForwards(t *testing.T) {
	for name, build := range settledSets() {
		if name == "the named function returns W's call" {
			continue // f returns a call, so it is not an always-nil function
		}

		for _, tags := range [][2]string{{"!tagx", "tagx"}, {"tagx", "!tagx"}} {
			t.Run(name+" "+tags[0], func(t *testing.T) {
				files, _ := build(tags[0], tags[1])

				f := findAlwaysNilIn(t, callAlwaysNilErrors(t, files), "f", "p/f.go")
				if !f.Fixable || !f.Propagate {
					t.Errorf("f fixable=%v propagate=%v reason=%q, want fixable with propagate", f.Fixable, f.Propagate, f.Reason)
				}
			})
		}
	}
}

func TestChangeSignature_RemoveReturnInterfaceVariantFindsEveryChangingDeclarationFirst(t *testing.T) {
	// T.Run, named in the request, returns W's call; W forwards T.Run under one tag.
	for _, tags := range [][2]string{{"!tagx", "tagx"}, {"tagx", "!tagx"}} {
		t.Run(tags[0], func(t *testing.T) {
			files := map[string]string{
				"p/f.go":   "package p\n\ntype R interface{ Run() (int, error) }\n\ntype T struct{}\n\nfunc (T) Run() (int, error) { return W() }\n\ntype U struct{}\n\nfunc (U) Run() (int, error) { return 2, nil }\n\nvar _, _ = R(T{}), R(U{})\n",
				"p/w_a.go": tagged(tags[0], "func W() (int, error) { return T{}.Run() }\n"),
				"p/w_b.go": tagged(tags[1], "func W() (int, error) { return 3, nil }\n"),
				"p/use.go": "package p\n\nfunc Use(r R) int {\n\tx, err := r.Run()\n\tif err != nil {\n\t\treturn 0\n\t}\n\treturn x\n}\n",
			}

			dir, isErr, msg := removeOf(t, files, "T.Run", "p/f.go", "int")
			if isErr {
				t.Fatalf("refused: %s", msg)
			}

			assertFileContains(t, dir, "p/f.go", "Run() int")
			assertFileContains(t, dir, "p/w_b.go", "func W() int { return 3 }")
			goVets(t, dir, "", "tagx")
		})
	}
}
