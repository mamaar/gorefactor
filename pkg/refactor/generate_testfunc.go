package refactor

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	gotypes "go/types"
	goversion "go/version"
	"slices"
	"strconv"
	"strings"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/types"
)

// TestName returns what the test of the function fn is called.
func TestName(fn *ast.FuncDecl) string {
	name := fn.Name.Name
	if receiver := receiverTypeName(fn); receiver != "" {
		name = receiver + "_" + name
	}

	if !token.IsExported(name) {
		return "Test_" + name
	}

	return "Test" + name
}

// TestFile returns the file that the tests of the file at path are written in.
func TestFile(path string) string { return strings.TrimSuffix(path, ".go") + "_test.go" }

// AddTest writes a table test of the function declared at offset of the file at
// path into its test file, which is made when there is none.
func (e *DefaultEngine) AddTest(ws *types.Workspace, path string, offset int) (*types.RefactoringPlan, error) {
	g := e.generator(ws)

	ev, found, err := g.at(path, offset)
	if err != nil {
		return nil, err
	}

	fn, _, ok := last[*ast.FuncDecl](found)
	if !ok {
		return nil, refuseGenerating("there is no function here")
	}

	name := fn.Name.Name
	if strings.HasSuffix(path, "_test.go") || fn.Recv == nil && (name == "init" || name == "main" || name == "_") {
		return nil, refuseGenerating("%s is not tested", name)
	}

	obj, ok := ev.info.Defs[fn.Name].(*gotypes.Func)
	if !ok {
		return nil, refuseGenerating("the type of %s is not known", name)
	}

	sig := obj.Signature()
	if sig.TypeParams().Len() > 0 || sig.RecvTypeParams().Len() > 0 {
		return nil, refuseGenerating("%s is generic: a test has to choose its type arguments", name)
	}

	testName := TestName(fn)

	for _, f := range ev.pkg.TestFiles {
		if f.AST.Scope != nil && f.AST.Scope.Lookup(testName) != nil {
			return nil, refuseGenerating("%s is declared in %s", testName, rootRelative(ws, f.Path))
		}
	}

	testPath := TestFile(path)

	file, pkg, err := ws.FindFile(testPath)
	created := err != nil

	if created {
		view := e.viewOf(ws)
		if view != nil && view.Sources().File(testPath) != nil {
			return nil, refuseGenerating("%s is not built here", rootRelative(ws, testPath))
		}

		file, pkg = &types.File{Path: testPath, Package: ev.pkg, OriginalContent: []byte("package " + ev.pkg.Name + "\n")}, ev.pkg

		file.AST, err = parser.ParseFile(ws.FileSet, testPath, file.OriginalContent, 0)
		if err != nil {
			return nil, fmt.Errorf("parse the new test file: %w", err)
		}
	}

	err = refuseDeclaredInLeftOut(ws, file, "", testName)
	if err != nil {
		return nil, err
	}

	imports := g.importsOf(pkg, file)
	external := strings.HasSuffix(file.AST.Name.Name, "_test")

	if external {
		if !obj.Exported() || sig.Recv() != nil && !namedOf(sig.Recv().Type()).Obj().Exported() {
			return nil, refuseGenerating("%s is unexported, and %s tests the package from outside", name, rootRelative(ws, testPath))
		}

		// The package under test is another to this file.
		imports.target = &types.Package{Path: pkg.Path + "_test"}
	}

	text, err := g.tableTest(testName, obj, imports, analysis.PackageGoVersion(ws, pkg.Dir))
	if err != nil {
		return nil, err
	}

	if !created {
		end := len(file.OriginalContent)
		if !bytes.HasSuffix(file.OriginalContent, []byte("\n")) {
			text = "\n" + text
		}

		g.insert(file, end, "\n"+text, "Add "+testName)

		return g.plan("adding " + testName)
	}

	var specs []string
	for _, n := range imports.needed {
		specs = append(specs, strings.TrimSpace(n.alias+" "+strconv.Quote(n.path)))
	}

	slices.Sort(specs)

	source, err := format.Source([]byte("package " + ev.pkg.Name + "\n\nimport (\n\t" + strings.Join(specs, "\n\t") + "\n)\n\n" + text))
	if err != nil {
		return nil, fmt.Errorf("format the new test file: %w", err)
	}

	// A file that does not exist yet cannot be verified.
	return &types.RefactoringPlan{
		Changes:       []types.Change{{File: testPath, NewText: string(source), Description: "Add " + testName}},
		AffectedFiles: []string{testPath},
		Impact:        &types.ImpactAnalysis{AffectedFiles: []string{testPath}},
		Reversible:    true,
	}, nil
}

// tableTest writes the test of fn.
func (g *generator) tableTest(testName string, fn *gotypes.Func, imports *interfaceImports, version string) (string, error) {
	qualified := func(path, name string) string {
		q := imports.qualifier(gotypes.NewPackage(path, name))
		return q + "."
	}

	sig := fn.Signature()
	taken := map[string]bool{"name": true}

	var fields, args []string

	field := func(name string, t gotypes.Type) (string, error) {
		text, err := typeText(t, imports)
		if err != nil {
			return "", err
		}

		name = unused(name, taken)
		taken[name] = true
		fields = append(fields, name+" "+text)

		return name, nil
	}

	called := fn.Name()

	switch {
	case sig.Recv() != nil:
		receiver, err := field("recv", namedOf(sig.Recv().Type()))
		if err != nil {
			return "", err
		}

		called = "tt." + receiver + "." + called
	case fn.Pkg().Path() != packagePathToImportPath(imports.ws, imports.target.Path):
		called = imports.qualifier(fn.Pkg()) + "." + called
	}

	for i := range sig.Params().Len() {
		p := sig.Params().At(i)

		if isContext(p.Type()) {
			if version != "" && goversion.Compare(version, "go1.24") < 0 {
				args = append(args, qualified("context", "context")+"Background()")
			} else {
				args = append(args, "t.Context()")
			}

			continue
		}

		name := p.Name()
		if name == "" || name == "_" {
			name = "arg"
		}

		name, err := field(name, p.Type())
		if err != nil {
			return "", err
		}

		arg := "tt." + name
		if sig.Variadic() && i == sig.Params().Len()-1 {
			arg += "..."
		}

		args = append(args, arg)
	}

	results := sig.Results().Len()
	fails := results > 0 && gotypes.Identical(sig.Results().At(results-1).Type(), gotypes.Universe.Lookup("error").Type())

	if fails {
		results--
	}

	var got, checks []string

	for i := range results {
		suffix := ""
		if i > 0 {
			suffix = strconv.Itoa(i)
		}

		t := sig.Results().At(i).Type()

		want, err := field("want"+suffix, t)
		if err != nil {
			return "", err
		}

		name := "got" + suffix
		got = append(got, name)

		differs := name + " != tt." + want
		if _, basic := t.Underlying().(*gotypes.Basic); !basic {
			differs = "!" + qualified("reflect", "reflect") + "DeepEqual(" + name + ", tt." + want + ")"
		}

		checks = append(checks, fmt.Sprintf("if %s {\nt.Errorf(\"%s() %s = %%v, want %%v\", %s, tt.%s)\n}\n", differs, fn.Name(), name, name, want))
	}

	if fails {
		wantErr := unused("wantErr", taken)
		taken[wantErr] = true
		fields = append(fields, wantErr+" bool")
		got = append(got, "err")
		checks = slices.Insert(checks, 0, fmt.Sprintf(
			"if (err != nil) != tt.%s {\nt.Fatalf(\"%s() error = %%v, wantErr %%v\", err, tt.%s)\n}\n", wantErr, fn.Name(), wantErr))
	}

	call := called + "(" + strings.Join(args, ", ") + ")"
	if len(got) > 0 {
		call = strings.Join(got, ", ") + " := " + call
	}

	testing := qualified("testing", "testing")

	text := fmt.Sprintf(`func %s(t *%sT) {
	tests := []struct {
		name string
		%s
	}{
		// TODO: Add test cases.
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *%sT) {
			%s
			%s})
	}
}
`, testName, testing, strings.Join(fields, "\n"), testing, call, strings.Join(checks, ""))

	source, err := format.Source([]byte(text))
	if err != nil {
		return "", fmt.Errorf("format the test: %w", err)
	}

	return string(source), nil
}

func isContext(t gotypes.Type) bool {
	named, ok := gotypes.Unalias(t).(*gotypes.Named)

	return ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == "context" && named.Obj().Name() == "Context"
}
