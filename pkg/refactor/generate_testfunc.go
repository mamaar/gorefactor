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

	head := ""
	// The test is built when the function it calls is.
	if expr := analysis.ConstraintOf(sourceOfFile(ev.file)).Expr; expr != nil {
		head = "//go:build " + expr.String() + "\n\n"
	}

	source, err := format.Source([]byte(head + "package " + ev.pkg.Name + "\n\nimport (\n\t" + strings.Join(specs, "\n\t") + "\n)\n\n" + text))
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

	// The names of the test must not hide the function it calls.
	hidden := map[string]bool{fn.Name(): sig.Recv() == nil}
	testingT, one, all := unused("t", hidden), unused("tt", hidden), unused("tests", hidden)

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

		called = one + "." + receiver + "." + called
	case fn.Pkg().Path() != packagePathToImportPath(imports.ws, imports.target.Path):
		called = imports.qualifier(fn.Pkg()) + "." + called
	}

	for i := range sig.Params().Len() {
		p := sig.Params().At(i)

		if isContext(p.Type()) {
			if version != "" && goversion.Compare(version, "go1.24") < 0 {
				args = append(args, qualified("context", "context")+"Background()")
			} else {
				args = append(args, testingT+".Context()")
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

		arg := one + "." + name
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

		// A func is only comparable to nil, and go vet refuses one that is printed.
		if _, function := t.Underlying().(*gotypes.Signature); function {
			wantNil := unused("wantNil"+suffix, taken)
			taken[wantNil] = true
			fields = append(fields, wantNil+" bool")
			name := "got" + suffix
			got = append(got, name)
			checks = append(checks, fmt.Sprintf("if (%s == nil) != %s.%s {\n%s.Errorf(\"%s() %s == nil is %%v, want %%v\", %s == nil, %s.%s)\n}\n",
				name, one, wantNil, testingT, fn.Name(), name, name, one, wantNil))

			continue
		}

		want, err := field("want"+suffix, t)
		if err != nil {
			return "", err
		}

		name := "got" + suffix
		got = append(got, name)

		differs := name + " != " + one + "." + want
		if _, basic := t.Underlying().(*gotypes.Basic); !basic {
			differs = "!" + qualified("reflect", "reflect") + "DeepEqual(" + name + ", " + one + "." + want + ")"
		}

		checks = append(checks, fmt.Sprintf("if %s {\n%s.Errorf(\"%s() %s = %%v, want %%v\", %s, %s.%s)\n}\n",
			differs, testingT, fn.Name(), name, name, one, want))
	}

	if fails {
		wantErr := unused("wantErr", taken)
		taken[wantErr] = true
		fields = append(fields, wantErr+" bool")
		got = append(got, "err")
		checks = slices.Insert(checks, 0, fmt.Sprintf(
			"if (err != nil) != %s.%s {\n%s.Fatalf(\"%s() error = %%v, wantErr %%v\", err, %s.%s)\n}\n",
			one, wantErr, testingT, fn.Name(), one, wantErr))
	}

	call := called + "(" + strings.Join(args, ", ") + ")"
	if len(got) > 0 {
		call = strings.Join(got, ", ") + " := " + call
	}

	testing := qualified("testing", "testing")

	text := fmt.Sprintf(`func %[1]s(%[2]s *%[3]sT) {
	%[4]s := []struct {
		name string
		%[5]s
	}{
		// TODO: Add test cases.
	}
	for _, %[6]s := range %[4]s {
		%[2]s.Run(%[6]s.name, func(%[2]s *%[3]sT) {
			%[7]s
			%[8]s})
	}
}
`, testName, testingT, testing, all, strings.Join(fields, "\n"), one, call, strings.Join(checks, ""))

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
