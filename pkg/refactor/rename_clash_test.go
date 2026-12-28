package refactor

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/mamaar/gorefactor/pkg/types"
)

type clashCase struct {
	name    string
	files   map[string]string
	newName string
	// want is part of the refusal, empty for a rename that keeps every build passing.
	want string
}

// runClashes renames what of names in p/ of each case: a symbol, "Type.method",
// "Type#field" or "package".
func runClashes(t *testing.T, what string, cases []clashCase) {
	t.Helper()

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			eng, dir := loadConfigsEngine(t, tc.files)
			pkg := filepath.Join(dir, "p")

			var plan *types.RefactoringPlan
			var err error

			typeName, method, isMethod := strings.Cut(what, ".")
			fieldOf, field, isField := strings.Cut(what, "#")

			switch {
			case what == "package":
				plan, err = eng.RenamePackage(eng.WorkspaceSet().Primary().Workspace, types.RenamePackageRequest{
					PackagePath: pkg, NewPackageName: tc.newName, UpdateImports: true,
				})
			case isMethod:
				plan, err = eng.RenameMethodAcrossConfigs(types.RenameMethodRequest{
					TypeName: typeName, MethodName: method, NewMethodName: tc.newName, PackagePath: pkg,
				})
			case isField:
				plan, err = eng.RenameFieldAcrossConfigs(types.RenameFieldRequest{
					TypeName: fieldOf, FieldName: field, NewFieldName: tc.newName, PackagePath: pkg,
				})
			default:
				plan, err = eng.RenameSymbolAcrossConfigs(types.RenameSymbolRequest{
					SymbolName: what, NewName: tc.newName, Package: pkg, Scope: types.PackageScope,
				})
			}

			if tc.want != "" {
				if err == nil {
					t.Fatalf("renamed: %+v", plan.Changes)
				}

				if !strings.Contains(err.Error(), tc.want) {
					t.Errorf("error = %q, want %q", err, tc.want)
				}

				return
			}

			if err != nil {
				t.Fatal(err)
			}

			applyEdits(t, eng, dir, plan)
			vetBuilds(t, dir, linuxBuild)
		})
	}
}

// inP is a module whose package p holds src, and the other files.
func inP(src string, more ...string) map[string]string {
	files := map[string]string{"p/p.go": "package p\n\n" + src}
	for i := 0; i < len(more); i += 2 {
		files[more[i]] = more[i+1]
	}

	return files
}

func TestRenameClash_PackageLevelFunction(t *testing.T) {
	helper := "func helper(s string) int { return len(s) }\n\nfunc Use() int { return helper(\"abc\") }\n"
	dotTest := func(body string) string {
		return "package p_test\n\nimport . \"example.com/threadtest/p\"\n\n" + body
	}
	exported := "func Foo() {}\n"

	runClashes(t, "helper", []clashCase{
		{"a builtin the package uses", inP(helper), "len", "len at p/p.go:3 would refer to the renamed helper"},
		{"init", inP(helper), "init", "init"},
		{"an import of another file", inP(helper, "p/q.go", "package p\n\nimport other \"fmt\"\n\nvar _ = other.Sprint\n"), "other", "other is already declared"},
		{"a dot import of a file", inP(helper, "p/q.go", "package p\n\nimport . \"strings\"\n\nvar _ = Trim\n"), "Trim", "Trim is already declared"},
		{"a type parameter around a use", inP(helper + "\nfunc G[n any](x [helper(\"\") * 0]n) {}\n"), "n", "refers to a local declaration"},
		{"a builtin only other packages use", inP(helper, "q/q.go", "package q\n\nvar V = len(\"\")\n"), "len", "len at"},
		{"a builtin nothing uses", inP(helper), "cap", ""},
		{"a name only a method has", inP(helper + "\ntype T struct{}\n\nfunc (T) Config() {}\n"), "Config", ""},
		{"a name of the external test package", inP(helper, "p/p_test.go", "package p_test\n\nfunc other() {}\n\nvar _ = other\n"), "other", ""},
		{"a name of the test files", inP(helper, "p/p_test.go", "package p\n\nfunc other() {}\n\nvar _ = other\n"), "other", "already exists"},
		{"a name a dot importer has", inP(helper, "q/q.go", "package q\n\nimport . \"example.com/threadtest/p\"\n\nfunc local() {}\n\nvar _, _ = local, Use\n"), "local", ""},
		{"an import's name in another file", inP(helper, "p/p_test.go", "package p_test\n\nimport \"strings\"\n\nvar _ = strings.Trim\n"), "strings", ""},
	})
	runClashes(t, "Foo", []clashCase{
		{"a local around a dot imported use", inP(exported, "p/p_test.go", dotTest("func f() {\n\tLocal := 1\n\t_ = Local\n\tFoo()\n}\n\nvar _ = f\n")), "Local", "refers to a local declaration"},
		{"a name a dot importing test declares", inP(exported, "p/p_test.go", dotTest("func Local() {}\n\nvar _, _ = Local, Foo\n")), "Local", "dot-imports"},
		{"a name a dot importer declares", inP(exported, "q/q.go", "package q\n\nimport . \"example.com/threadtest/p\"\n\nfunc Local() {}\n\nvar _, _ = Local, Foo\n"), "Local", "dot-imports"},
	})
	runClashes(t, "Exported", []clashCase{
		{
			"declared for tests, a name another dot importer declares",
			inP("func Use() {}\n", "p/export_test.go", "package p\n\nfunc Exported() {}\n",
				"q/q.go", "package q\n\nimport . \"example.com/threadtest/p\"\n\nfunc Local() {}\n\nvar _, _ = Local, Use\n"),
			"Local", "",
		},
		{
			"declared for tests, a name its dot importing test declares",
			inP("func Use() {}\n", "p/export_test.go", "package p\n\nfunc Exported() {}\n",
				"p/p_test.go", dotTest("func Local() {}\n\nvar _, _ = Local, Exported\n")),
			"Local", "dot-imports",
		},
	})
}

func TestRenameClash_TypesVarsAndConstants(t *testing.T) {
	src := "type T struct{}\n\nvar V = 1\n\nconst C = 2\n\nvar W, X, Y = T{}, V, C\n\nfunc f(s string) (error, bool, *int) { return nil, true, nil }\n"

	runClashes(t, "T", []clashCase{
		{"a builtin type", inP(src), "string", "would refer to the renamed T"},
		{"init", inP(src), "init", "init"},
	})
	runClashes(t, "V", []clashCase{
		{"nil", inP(src), "nil", "would refer to the renamed V"},
	})
	runClashes(t, "C", []clashCase{
		{"true", inP(src), "true", "would refer to the renamed C"},
		{"error", inP(src), "error", "would refer to the renamed C"},
	})
}

func TestRenameClash_PackageName(t *testing.T) {
	files := inP("func F() {}\n", "q/q.go", "package q\n\nimport \"example.com/threadtest/p\"\n\nvar _ = p.F\n")

	runClashes(t, "package", []clashCase{
		{"init", files, "init", "init"},
		{"main", files, "main", "main"},
		{"a test package", files, "p_test", "_test"},
	})
}
