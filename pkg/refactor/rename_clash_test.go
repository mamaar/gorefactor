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

func TestRenameClash_PackageName(t *testing.T) {
	files := inP("func F() {}\n", "q/q.go", "package q\n\nimport \"example.com/threadtest/p\"\n\nvar _ = p.F\n")

	runClashes(t, "package", []clashCase{
		{"init", files, "init", "init"},
		{"main", files, "main", "main"},
		{"a test package", files, "p_test", "_test"},
	})
}
