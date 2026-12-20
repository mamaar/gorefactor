package tests_test

import (
	"strings"
	"testing"
)

func TestChangeSignature_RemoveReturnDoesNotCrashOnExpressionsWithoutAType(t *testing.T) {
	const noImport = "package p\n\nimport \"example.org/missing/x\"\n\n"

	bodies := map[string]string{
		"a slice of a call of a missing import": noImport + "func f() (out []byte, err error) {\n\treturn x.Bytes()[:4], nil\n}\n",
		"a slice of an undefined call":          "package p\n\nfunc f() (out []byte, err error) {\n\treturn undef()[:4], nil\n}\n",
		"an address of an undefined element":    "package p\n\nfunc f() (out *byte, err error) {\n\treturn &undef()[0], nil\n}\n",
		"a slice of a cgo array conversion":     "package p\n\n// static int vals[4];\nimport \"C\"\n\nimport \"unsafe\"\n\nfunc f(n int) (out []byte, err error) {\n\treturn (*[1 << 30]byte)(unsafe.Pointer(&C.vals[0]))[:n:n], nil\n}\n",
		"a slice of a cgo call":                 "package p\n\n// #include <stdlib.h>\nimport \"C\"\n\nimport \"unsafe\"\n\nfunc f(n int) (out []byte, err error) {\n\treturn C.GoBytes(unsafe.Pointer(C.malloc(1)), 1)[:1], nil\n}\n",
	}
	for name, f := range bodies {
		files := map[string]string{
			"q/q.go": "package q\n\nfunc G() (int, error) { return 1, nil }\n\nfunc U() int {\n\tx, err := G()\n\tif err != nil {\n\t\treturn 0\n\t}\n\treturn x\n}\n",
			"p/f.go": f,
		}

		t.Run(name+" does not stop remove_return", func(t *testing.T) {
			_, _, msg := removeOf(t, files, "f", "p/f.go", "[]byte")
			if strings.Contains(msg, "panic") || strings.Contains(msg, "internal error") {
				t.Errorf("remove_return crashed: %s", msg)
			}
		})

		t.Run(name+" does not stop detect_always_nil_errors", func(t *testing.T) {
			g := findAlwaysNilIn(t, callAlwaysNilErrors(t, files), "G", "q/q.go")
			if !g.Fixable {
				t.Errorf("G fixable=false (%s), want fixable", g.Reason)
			}
		})
	}

	t.Run("a slice of a typed array result variable is still refused", func(t *testing.T) {
		files := map[string]string{"p/f.go": "package p\n\nfunc mk() ([4]byte, error) { return [4]byte{}, nil }\n\nfunc f() (a [4]byte, err error) {\n\ta, err = mk()\n\tif err != nil {\n\t\treturn a, nil\n\t}\n\tdefer func() { println(len(a[:])) }()\n\treturn a, nil\n}\n"}

		dir, isErr, msg := removeOf(t, files, "f", "p/f.go", "[4]byte")
		wantRefusedUnchanged(t, files, dir, isErr, msg, "f.go:", "err")
	})
}

func TestChangeSignature_RemoveReturnRefusesAColonEqualsThatGivesTheResultAnotherType(t *testing.T) {
	const pre = "package p\n\ntype Found bool\n\ntype F float64\n\n"

	works := map[string]string{
		"a constant shift":      "func f() (s string, size int) {\n\ts, size, step := \"a\", 1<<10, 2\n\tprintln(step, size)\n\treturn s, 0\n}\n",
		"a variable shift":      "func f(a uint) (s string, size int) {\n\ts, size, step := \"a\", 1<<a, 2\n\tprintln(step, size)\n\treturn s, 0\n}\n",
		"min of typed ints":     "func f(a, b int) (s string, size int) {\n\ts, size, step := \"a\", min(a, b), 2\n\tprintln(step, size)\n\treturn s, 0\n}\n",
		"a comma-ok on a bool":  "func f(m map[int]string) (s string, ok bool) {\n\tv, ok := m[1]\n\tprintln(v, ok)\n\treturn s, false\n}\n",
		"a type assertion bool": "func f(x any) (s string, ok bool) {\n\tv, ok := x.(int)\n\tprintln(v, ok)\n\treturn s, false\n}\n",
	}
	for name, f := range works {
		t.Run(name+" keeps the type and is removed", func(t *testing.T) {
			dir, isErr, msg := removeOf(t, map[string]string{"p/f.go": pre + f}, "f", "p/f.go", "string")
			if isErr {
				t.Fatalf("refused: %s", msg)
			}

			goVets(t, dir, "")
		})
	}

	refused := map[string]string{
		"a comma-ok on a named bool":            "func f(m map[int]string) (s string, ok Found) {\n\tv, ok := m[1]\n\tprintln(v, ok)\n\treturn s, false\n}\n",
		"a type assertion on a named bool":      "func f(x any) (s string, ok Found) {\n\tv, ok := x.(int)\n\tprintln(v, ok)\n\treturn s, false\n}\n",
		"a receive on a named bool":             "func f(c chan int) (s string, ok Found) {\n\tv, ok := <-c\n\tprintln(v, ok)\n\treturn s, false\n}\n",
		"min of typed floats for a named float": "func f(a, b float64) (s string, size F) {\n\ts, size, step := \"a\", min(a, b), 2\n\tprintln(step, size)\n\treturn s, 0\n}\n",
		"a shift for a named int":               "type N int\n\nfunc f(a uint) (s string, size N) {\n\ts, size, step := \"a\", 1<<a, 2\n\tprintln(step, size)\n\treturn s, 0\n}\n",
	}
	for name, f := range refused {
		t.Run(name+" is refused with the reason", func(t *testing.T) {
			files := map[string]string{"p/f.go": pre + f}

			dir, isErr, msg := removeOf(t, files, "f", "p/f.go", "string")
			wantRefusedUnchanged(t, files, dir, isErr, msg, "f.go:", "another type")
		})
	}

	t.Run("a forwarder's := that gives the variable another type is refused with the reason", func(t *testing.T) {
		files := map[string]string{
			"p/f.go": "package p\n\nfunc f() (int, error) { return 1, nil }\n",
			"p/w.go": "package p\n" + redefineHelpers + "\nfunc W() int {\n\tx, err := f()\n\tif err != nil {\n\t\treturn 0\n\t}\n\ty, err := hE()\n\tprintln(x, y, err == nil)\n\treturn x\n}\n",
		}

		dir, isErr, msg := removeOf(t, files, "f", "p/f.go", "int")
		wantRefusedUnchanged(t, files, dir, isErr, msg, "w.go:", "another type")
	})
}

func TestChangeSignature_RemoveReturnSaysWhenTheTypeOfAColonEqualsIsUnknown(t *testing.T) {
	t.Run("a named result", func(t *testing.T) {
		files := map[string]string{"p/f.go": "package p\n\nfunc f() (s string, ok bool) {\n\tv, ok := missing.Get()\n\tprintln(v, ok)\n\treturn s, false\n}\n"}

		dir, isErr, msg := removeOf(t, files, "f", "p/f.go", "string")
		wantRefusedUnchanged(t, files, dir, isErr, msg, "f.go:", "is unknown")
	})

	t.Run("a forwarder's variable", func(t *testing.T) {
		files := map[string]string{
			"p/f.go": "package p\n\nfunc f() (int, error) { return 1, nil }\n",
			"p/w.go": "package p\n\nfunc W() int {\n\tx, err := f()\n\tif err != nil {\n\t\treturn 0\n\t}\n\ty, err := missing.Get()\n\tprintln(x, y, err == nil)\n\treturn x\n}\n",
		}

		dir, isErr, msg := removeOf(t, files, "f", "p/f.go", "int")
		wantRefusedUnchanged(t, files, dir, isErr, msg, "w.go:", "is unknown")
	})
}

func TestAlwaysNilErrors_ConfirmingAcrossConfigurationsListsNoCheckedFileAsUncovered(t *testing.T) {
	files := map[string]string{
		"p/f.go":   tagged("tagx", "func f() (int, error) { return 1, nil }\n\nfunc W() (int, error) { return f() }\n"),
		"p/use.go": tagged("tagx", "func Use() int {\n\tx, err := W()\n\tif err != nil {\n\t\treturn 0\n\t}\n\treturn x\n}\n"),
		"p/o.go":   tagged("!tagx", "func Other() int { return 1 }\n"),
	}

	out := callAlwaysNilErrors(t, files)

	f := findAlwaysNilIn(t, out, "f", "p/f.go")
	if !f.Fixable {
		t.Fatalf("f not fixable (%s): the confirmation did not run", f.Reason)
	}

	if len(out.Uncovered) != 0 {
		t.Errorf("uncovered_files = %s, want none: every file is checked under some configuration", out.Uncovered)
	}
}
