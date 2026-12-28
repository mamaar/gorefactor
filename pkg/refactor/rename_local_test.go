package refactor

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mamaar/gorefactor/pkg/types"
)

// renameAt renames the identifier at the first « of p/p.go, or of the file
// that has one, after stripping the « » marks.
func renameAt(t *testing.T, marked map[string]string, newName string) (*DefaultEngine, string, *types.RefactoringPlan, error) {
	t.Helper()

	files := map[string]string{}
	file, offset := "", -1

	for name, src := range marked {
		at := strings.Index(src, "«")
		if at >= 0 && (file == "" || name == "p/p.go") {
			file, offset = name, at
		}

		files[name] = strings.NewReplacer("«", "", "»", "").Replace(src)
	}

	eng, dir := loadConfigsEngine(t, files)
	plan, err := eng.RenameLocalAcrossConfigs(types.RenameLocalRequest{File: filepath.Join(dir, file), Offset: offset, NewName: newName})

	return eng, dir, plan, err
}

// applyEdits writes the edits of plan and nothing else, as an editor does.
func applyEdits(t *testing.T, eng *DefaultEngine, dir string, plan *types.RefactoringPlan) {
	t.Helper()

	byFile := map[string][]types.Change{}
	for _, c := range plan.Changes {
		byFile[c.File] = append(byFile[c.File], c)
	}

	for file, changes := range byFile {
		rel, err := filepath.Rel(dir, file)
		if err != nil {
			t.Fatal(err)
		}

		content, err := eng.serializer.ApplyChangesToContent([]byte(readFile(t, dir, rel)), changes)
		if err != nil {
			t.Fatal(err)
		}

		err = os.WriteFile(file, content, 0o600)
		if err != nil {
			t.Fatal(err)
		}
	}
}

// renamed is marked with every «marked» text replaced by newName.
func renamed(marked, newName string) string {
	var out strings.Builder

	for {
		before, rest, found := strings.Cut(marked, "«")
		out.WriteString(before)

		if !found {
			return out.String()
		}

		_, marked, _ = strings.Cut(rest, "»")

		out.WriteString(newName)
	}
}

func TestRenameLocal_RenamesEveryUse(t *testing.T) {
	cases := []struct {
		name  string
		files map[string]string
	}{
		{"variable", map[string]string{"p/p.go": "package p\n\nfunc F() int {\n\t«a» := 1\n\t«a», b := 2, 3\n\tfunc() { «a» += b }()\n\n\treturn «a»\n}\n"}},
		{"constant", map[string]string{"p/p.go": "package p\n\nfunc F() int {\n\tconst «a» = 1\n\n\treturn «a» + «a»\n}\n"}},
		{"type", map[string]string{"p/p.go": "package p\n\nfunc F() any {\n\ttype «a» struct{ next *«a» }\n\n\treturn []«a»{{}}\n}\n"}},
		{"parameter", map[string]string{"p/p.go": "package p\n\nfunc F(«a» int) int { return «a» }\n"}},
		{"result", map[string]string{"p/p.go": "package p\n\nfunc F() («a» int) {\n\t«a» = 1\n\treturn\n}\n"}},
		{"receiver", map[string]string{"p/p.go": "package p\n\ntype T struct{ n int }\n\nfunc («a» *T) N() int { return «a».n }\n"}},
		{"parameter of a func type", map[string]string{"p/p.go": "package p\n\ntype F func(«a» int)\n"}},
		{"parameter of an interface method", map[string]string{"p/p.go": "package p\n\ntype I interface{ M(«a» int) }\n"}},
		{"type parameter of a function", map[string]string{"p/p.go": "package p\n\nfunc F[«a» any](x «a», y []«a») «a» {\n\tvar q «a» = x\n\treturn q\n}\n"}},
		{"type parameter of a type", map[string]string{"p/p.go": "package p\n\ntype S[«a» any] struct{ v «a» }\n"}},
		{"type parameter of a receiver", map[string]string{"p/p.go": "package p\n\ntype S[T any] struct{ v T }\n\nfunc (s S[«a»]) Get() «a» {\n\tvar v «a» = s.v\n\treturn v\n}\n"}},
		{"generic parameter", map[string]string{"p/p.go": "package p\n\nfunc F[T any](«a» T) T { return «a» }\n\nvar _ = F(1)\n"}},
		{"label", map[string]string{"p/p.go": "package p\n\nfunc F(n int) {\n«a»:\n\tfor n > 0 {\n\t\tfor n > 1 {\n\t\t\tcontinue «a»\n\t\t}\n\t\tbreak «a»\n\t}\n\n\t_ = func() {\n\tb:\n\t\tgoto b\n\t}\n}\n"}},
		{"label named like a variable", map[string]string{"p/p.go": "package p\n\nfunc F(b int) {\n«a»:\n\tfor b > 0 {\n\t\tbreak «a»\n\t}\n}\n"}},
		{"type switch from the guard", map[string]string{"p/p.go": "package p\n\nfunc F(v any) any {\n\tswitch «a» := v.(type) {\n\tcase int:\n\t\treturn «a» + 1\n\tcase string:\n\t\treturn «a» + \"\"\n\tdefault:\n\t\treturn «a»\n\t}\n}\n"}},
		{"type switch from a use", map[string]string{"p/p.go": "package p\n\nfunc F(v any) int {\n\tswitch x := v.(type) {\n\tcase int:\n\t\treturn x\n\t}\n\n\treturn 0\n}\n"}},
		{"explicit import name", map[string]string{"p/p.go": "package p\n\nimport «f» \"strings\"\n\nvar V = «f».ToUpper(\"\")\n"}},
		{"parameter named like its type", map[string]string{"p/p.go": "package p\n\ntype a int\n\nfunc F(«x» a) a { return «x» }\n"}},
		{"field named like the local", map[string]string{"p/p.go": "package p\n\ntype T struct{ x int }\n\nfunc F(«x» int) T { return T{x: «x»} }\n"}},
		{"map key", map[string]string{"p/p.go": "package p\n\nfunc F(«x» string) map[string]int { return map[string]int{«x»: 1} }\n"}},
		{"new name declared in an inner scope without uses", map[string]string{"p/p.go": "package p\n\nfunc F(«x» int) int {\n\t{\n\t\ta := 2\n\t\t_ = a\n\t}\n\n\treturn «x»\n}\n"}},
		{"new name used before the declaration", map[string]string{"p/p.go": "package p\n\nvar a = 1\n\nfunc F() int {\n\tb := a\n\t«x» := 2\n\n\treturn «x» + b\n}\n"}},
		{"in-package test file", map[string]string{"p/a.go": "package p\n", "p/p_test.go": "package p\n\nimport \"testing\"\n\nfunc TestF(t *testing.T) {\n\t«x» := t\n\t«x».Log()\n}\n"}},
		{"external test file", map[string]string{"p/a.go": "package p\n", "p/p_test.go": "package p_test\n\nimport \"testing\"\n\nfunc TestF(«x» *testing.T) { «x».Log() }\n"}},
		{"nested module", map[string]string{"p/a.go": "package p\n", "sub/go.mod": "module example.com/sub\n\ngo 1.22\n", "sub/s.go": "package sub\n\nfunc F(«x» int) int { return «x» }\n"}},
		{"after an emoji", map[string]string{"p/p.go": "package p\n\nvar S, V = \"\U0001F600\", func(«x» int) int { return «x» }\n"}},
		{"file of another build configuration", map[string]string{"p/a.go": "package p\n", "p/w_windows.go": "package p\n\nfunc F(«x» int) int { return «x» }\n"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			newName := "a"
			if strings.Contains(tc.files["p/p.go"], "«a»") {
				newName = "z"
			}

			if strings.Contains(tc.name, "from a use") {
				newName = "y"
				tc.files["p/p.go"] = "package p\n\nfunc F(v any) int {\n\tswitch «x» := v.(type) {\n\tcase int:\n\t\treturn «x»\n\t}\n\n\treturn 0\n}\n"
			}

			eng, dir, plan, err := renameAt(t, tc.files, newName)
			if err != nil {
				t.Fatal(err)
			}

			applyEdits(t, eng, dir, plan)

			for name, src := range tc.files {
				got := readFile(t, dir, name)
				if got != renamed(src, newName) {
					t.Errorf("%s:\n%s\nwant:\n%s", name, got, renamed(src, newName))
				}
			}

			vetBuilds(t, dir, linuxBuild, windowsBuild)

			if tc.files["sub/go.mod"] != "" {
				vetBuilds(t, filepath.Join(dir, "sub"), linuxBuild)
			}
		})
	}
}

func TestRenameLocal_AtAUseOfTheNameAndAtItsEnd(t *testing.T) {
	src := "package p\n\nfunc F(x int) int {\n\tswitch y := any(x).(type) {\n\tcase int:\n\t\treturn y\n\t}\n\n\treturn 0\n}\n"

	for name, offset := range map[string]int{
		"use of a type switch variable": strings.Index(src, "return y") + len("return "),
		"end of the name":               strings.Index(src, "y :=") + 1,
	} {
		t.Run(name, func(t *testing.T) {
			eng, dir := loadConfigsEngine(t, map[string]string{"p/p.go": src})

			plan, err := eng.RenameLocalAcrossConfigs(types.RenameLocalRequest{File: filepath.Join(dir, "p/p.go"), Offset: offset, NewName: "z"})
			if err != nil {
				t.Fatal(err)
			}

			if len(plan.Changes) != 2 {
				t.Errorf("changes = %+v, want the guard and the use", plan.Changes)
			}
		})
	}
}

func TestRenameLocal_AliasesAnImportThatHasNoName(t *testing.T) {
	src := "package p\n\nimport \"strings\"\n\nvar V = strings.ToUpper(\"\")\n"
	want := "package p\n\nimport s \"strings\"\n\nvar V = s.ToUpper(\"\")\n"

	for name, offset := range map[string]int{
		"at a use":  strings.Index(src, "strings.To"),
		"at a path": strings.Index(src, "strings\""),
	} {
		t.Run(name, func(t *testing.T) {
			eng, dir := loadConfigsEngine(t, map[string]string{"p/p.go": src})

			plan, err := eng.RenameLocalAcrossConfigs(types.RenameLocalRequest{File: filepath.Join(dir, "p/p.go"), Offset: offset, NewName: "s"})
			if err != nil {
				t.Fatal(err)
			}

			applyEdits(t, eng, dir, plan)

			if got := readFile(t, dir, "p/p.go"); got != want {
				t.Errorf("got:\n%s", got)
			}

			vetBuilds(t, dir, linuxBuild)
		})
	}
}

func TestRenameLocal_Refuses(t *testing.T) {
	one := func(src string) map[string]string { return map[string]string{"p/p.go": src} }
	param := one("package p\n\nfunc F(«x» int) int { return x }\n")

	cases := []struct {
		name    string
		files   map[string]string
		newName string
		want    string
	}{
		{"not an identifier", param, "a-b", `"a-b" is not an identifier`},
		{"keyword", param, "func", `"func" is a keyword`},
		{"blank", param, "_", "_"},
		{"same name", param, "x", "already"},
		{"blank target", one("package p\n\nfunc F(«_» int) {}\n"), "a", "_ cannot be renamed"},
		{"declared in the same scope", one("package p\n\nfunc F(«x» int) int {\n\ta := x\n\treturn a\n}\n"), "a", "a is already declared in that scope (p/p.go:4)"},
		{"declared as a type parameter of the same function", one("package p\n\nfunc F[a any](«x» int) int { return x }\n"), "a", "already declared in that scope (p/p.go:3)"},
		{"declared in a type switch clause", one("package p\n\nfunc F(v any) int {\n\tswitch «x» := v.(type) {\n\tcase int:\n\t\ta := 1\n\t\treturn x + a\n\t}\n\treturn 0\n}\n"), "a", "already declared in that scope (p/p.go:6)"},
		{"label declared", one("package p\n\nfunc F() {\n«x»:\n\tfor {\n\t\tbreak x\n\t}\na:\n\tfor {\n\t\tbreak a\n\t}\n}\n"), "a", "already declared in that scope (p/p.go:8)"},
		{"shadowed", one("package p\n\nfunc F(«x» int) int {\n\t{\n\t\ta := 2\n\t\treturn x + a\n\t}\n}\n"), "a", "at p/p.go:6 the name a refers to a local declaration (p/p.go:5)"},
		{"captures an outer local", one("package p\n\nfunc F(a int) int {\n\t{\n\t\t«x» := 2\n\t\treturn x + a\n\t}\n}\n"), "a", "a at p/p.go:6 would refer to the renamed x"},
		{"captures a package name", one("package p\n\nvar a = 1\n\nfunc F(«x» int) int { return x + a }\n"), "a", "a at p/p.go:5 would refer to the renamed x"},
		{"captures a builtin", one("package p\n\nfunc F(«x» []int) int { return len(x) }\n"), "len", "len at p/p.go:3 would refer to the renamed x"},
		{"captures a type of the signature", one("package p\n\nfunc F[«T» any](x int, y T) {}\n"), "int", "int at p/p.go:3 would refer to the renamed T"},
		{"import declared in the file", one("package p\n\nimport (\n\t\"os\"\n\t«s» \"strings\"\n)\n\nvar V, W = s.ToUpper(\"\"), os.Args\n"), "os", "already declared"},
		{"import declared in the package", map[string]string{"p/p.go": "package p\n\nimport «s» \"strings\"\n\nvar V = s.ToUpper(\"\")\n", "p/q.go": "package p\n\nfunc a() {}\n"}, "a", "already declared in that scope (p/q.go:3)"},
		{"import shadowed", one("package p\n\nimport «s» \"strings\"\n\nfunc F(a string) string { return s.ToUpper(a) }\n"), "a", "the name a refers to a local declaration"},
		{"import named init", one("package p\n\nimport «s» \"strings\"\n\nvar V = s.ToUpper(\"\")\n"), "init", "init"},
		{"embedded local type", one("package p\n\nfunc F() int {\n\ttype «x» struct{ n int }\n\ttype s struct{ *x }\n\treturn s{x: &x{}}.x.n\n}\n"), "a", "embedded at p/p.go:5"},
		{"unresolved use", one("package p\n\nfunc F(«x» int) {\n\tvar v Missing = Missing{x: 1}\n\t_, _ = v, x\n}\n"), "a", "x at p/p.go:4 does not resolve"},
		{"syntax error", one("package p\n\nfunc F(«x» int) int {\n\treturn x +\n}\n"), "a", "syntax error"},
		{"captured only under another configuration", map[string]string{"p/p.go": "package p\n\nfunc F(«x» int) int { return x + a() }\n", "p/a_linux.go": "package p\n\nfunc a() int { return 1 }\n", "p/a_windows.go": "package p\n\nfunc a() int { return 2 }\n"}, "a", "would refer to the renamed x"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, _, plan, err := renameAt(t, tc.files, tc.newName)
			if err == nil {
				t.Fatalf("renamed: %+v", plan.Changes)
			}

			if !strings.Contains(err.Error(), tc.want) || errors.Is(err, ErrNotLocal) {
				t.Errorf("error = %q, want %q", err, tc.want)
			}
		})
	}
}

func TestRenameLocal_SaysWhatIsNotALocalName(t *testing.T) {
	for name, src := range map[string]string{
		"package-level":  "package p\n\nfunc «F»() {}\n",
		"field":          "package p\n\ntype T struct{ «n» int }\n",
		"method":         "package p\n\ntype T struct{}\n\nfunc (T) «M»() {}\n",
		"builtin":        "package p\n\nvar V = «len»(\"\")\n",
		"member":         "package p\n\nimport \"strings\"\n\nvar V = strings.«ToUpper»(\"\")\n",
		"package clause": "package «p»\n",
		"keyword":        "package p\n\n«func» F() {}\n",
		"empty switch":   "package p\n\nfunc F(v any) {\n\tswitch «x» := v.(type) {\n\t}\n}\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, _, _, err := renameAt(t, map[string]string{"p/p.go": src}, "a")
			if !errors.Is(err, ErrNotLocal) {
				t.Errorf("error = %v, want ErrNotLocal", err)
			}
		})
	}
}
