package lsp

// The code actions that generate code. What repairs a compile error is a quick
// fix tied to it; filling is offered by the types of the package, and the rest
// by syntax, as the other actions are.

import (
	"encoding/json"
	"go/ast"
	"go/token"
	gotypes "go/types"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/mamaar/gorefactor/pkg/navigation"
	"github.com/mamaar/gorefactor/pkg/refactor"
	"github.com/mamaar/gorefactor/pkg/types"
)

const sourceAddTest = "source.addTest"

var (
	lacksMethods = regexp.MustCompile(`(?:.*: )?(\S.*?) does not implement (.+) \(missing method `)
	lacksName    = regexp.MustCompile(`^undefined: (\w+)$|\.(\w+) undefined \(type .* has no field or method `)
)

// repair is the action that fixes the first compile error at the selection that
// fix has a title for.
func (at *selected) repair(
	fix func(d navigation.Diagnostic) (title string, plan func(*refactor.DefaultEngine, *types.Workspace) (*types.RefactoringPlan, error)),
) *refactoring {
	for _, d := range at.errors() {
		title, plan := fix(d)
		if title != "" {
			return &refactoring{title: title, prepare: planned(plan), repairs: []navigation.Diagnostic{d}}
		}
	}

	return nil
}

func stubMethods(at *selected) *refactoring {
	return at.repair(func(d navigation.Diagnostic) (string, func(*refactor.DefaultEngine, *types.Workspace) (*types.RefactoringPlan, error)) {
		m := lacksMethods.FindStringSubmatch(d.Message)
		if m == nil {
			return "", nil
		}

		return "Declare the missing methods of " + m[1] + " for " + m[2],
			func(engine *refactor.DefaultEngine, ws *types.Workspace) (*types.RefactoringPlan, error) {
				return engine.StubMethods(ws, at.path, d.Offset)
			}
	})
}

func declareName(at *selected) *refactoring {
	return at.repair(func(d navigation.Diagnostic) (string, func(*refactor.DefaultEngine, *types.Workspace) (*types.RefactoringPlan, error)) {
		m := lacksName.FindStringSubmatch(d.Message)
		switch {
		case m == nil || at.namesType(d.Offset):
			return "", nil
		// Nothing says what type a name has that is only selected from.
		case m[1] != "" && at.selectsFrom(d.Offset):
			return "", nil
		case m[2] != "" && !at.canDeclare(d.Offset):
			return "", nil
		}

		return "Declare " + m[1] + m[2],
			func(engine *refactor.DefaultEngine, ws *types.Workspace) (*types.RefactoringPlan, error) {
				return engine.Declare(ws, at.path, d.Offset)
			}
	})
}

// selectsFrom reports whether the name at offset is what something is selected
// from.
func (at *selected) selectsFrom(offset int) bool {
	found := false

	ast.Inspect(at.file, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if ok {
			x, named := sel.X.(*ast.Ident)
			found = found || named && at.offset(x.Pos()) == offset
		}

		return !found
	})

	return found
}

// namesType reports whether what begins at offset stands where a type does,
// which is not declared here.
func (at *selected) namesType(offset int) bool {
	found := false

	ast.Inspect(at.file, func(n ast.Node) bool {
		var t ast.Expr

		switch n := n.(type) {
		case *ast.Field:
			t = n.Type
		case *ast.ValueSpec:
			t = n.Type
		case *ast.CompositeLit:
			t = n.Type
		case *ast.TypeAssertExpr:
			t = n.Type
		}

		found = found || t != nil && at.offset(t.Pos()) <= offset && offset < at.offset(t.End())

		return !found
	})

	return found
}

func fillStruct(at *selected) *refactoring {
	lit, _, ok := innermost[*ast.CompositeLit](at.enclosing())
	if !ok {
		return nil
	}

	title := "Fill struct"

	switch t := lit.Type.(type) {
	case *ast.ArrayType, *ast.MapType:
		return nil
	case *ast.Ident, *ast.SelectorExpr:
		title = "Fill " + gotypes.ExprString(t)
	}

	position := at.offset(lit.Lbrace)
	if !at.canFill(position) {
		return nil
	}

	return &refactoring{title: title, prepare: planned(
		func(engine *refactor.DefaultEngine, ws *types.Workspace) (*types.RefactoringPlan, error) {
			return engine.FillStruct(ws, at.path, position)
		})}
}

func fillSwitch(at *selected) *refactoring {
	var body *ast.BlockStmt

	for _, n := range at.enclosing() {
		switch s := n.(type) {
		case *ast.SwitchStmt:
			body = s.Body
		case *ast.TypeSwitchStmt:
			body = s.Body
		case *ast.CaseClause:
			// Within a case the cursor is about its code, not the switch.
			if at.from > at.offset(s.Colon) {
				body = nil
			}
		}
	}

	// With a default, the new cases would take the values it handles.
	if body == nil || slices.ContainsFunc(body.List, func(s ast.Stmt) bool {
		clause, ok := s.(*ast.CaseClause)

		return ok && clause.List == nil
	}) {
		return nil
	}

	position := at.offset(body.Lbrace)
	if !at.canFill(position) {
		return nil
	}

	return &refactoring{title: "Fill switch", prepare: planned(
		func(engine *refactor.DefaultEngine, ws *types.Workspace) (*types.RefactoringPlan, error) {
			return engine.FillSwitch(ws, at.path, position)
		})}
}

func structTags(add bool, title string) func(at *selected) *refactoring {
	return func(at *selected) *refactoring {
		changes := refactor.StructTagChanges(at.fset, at.file, at.path, at.content, at.from, at.to, add)
		if len(changes) == 0 {
			return nil
		}

		return &refactoring{title: title, prepare: planned(
			func(engine *refactor.DefaultEngine, ws *types.Workspace) (*types.RefactoringPlan, error) {
				return engine.ChangeStructTags(ws, at.path, at.from, at.to, add)
			})}
	}
}

func addTest(at *selected) *refactoring {
	fn, _, ok := innermost[*ast.FuncDecl](at.enclosing())
	if !ok || !at.holds(fn.Name) || strings.HasSuffix(at.path, "_test.go") {
		return nil
	}

	name := fn.Name.Name
	if fn.Recv == nil && (name == "init" || name == "main" || name == "_") || fn.Type.TypeParams != nil || genericReceiver(fn) {
		return nil
	}

	testName, testFile := refactor.TestName(fn), refactor.TestFile(at.path)
	exists := false

	for _, f := range at.siblings {
		if f.AST == nil || !strings.HasSuffix(f.Name, "_test.go") {
			continue
		}

		if f.AST.Scope != nil && f.AST.Scope.Lookup(testName) != nil {
			return nil
		}

		if f.Path == testFile {
			exists = true

			if strings.HasSuffix(f.AST.Name.Name, "_test") && (!token.IsExported(name) || fn.Recv != nil && !token.IsExported(receiverName(fn))) {
				return nil
			}
		}
	}

	if !exists {
		_, err := os.Stat(testFile)
		if err == nil || !at.createsFiles {
			return nil
		}
	}

	position := at.offset(fn.Name.Pos())

	return &refactoring{title: "Add test " + testName, prepare: planned(
		func(engine *refactor.DefaultEngine, ws *types.Workspace) (*types.RefactoringPlan, error) {
			return engine.AddTest(ws, at.path, position)
		})}
}

// genericReceiver reports whether fn is a method of a generic type.
func genericReceiver(fn *ast.FuncDecl) bool {
	if fn.Recv == nil {
		return false
	}

	t := fn.Recv.List[0].Type

	star, ok := ast.Unparen(t).(*ast.StarExpr)
	if ok {
		t = star.X
	}

	switch ast.Unparen(t).(type) {
	case *ast.IndexExpr, *ast.IndexListExpr:
		return true
	}

	return false
}

// MarshalJSON writes an edit of a document, or an operation on a file.
func (d documentEdit) MarshalJSON() ([]byte, error) {
	if d.Kind != "" {
		return json.Marshal(struct {
			Kind   string `json:"kind"`
			URI    string `json:"uri,omitempty"`
			OldURI string `json:"oldUri,omitempty"`
			NewURI string `json:"newUri,omitempty"`
		}{d.Kind, d.URI, d.OldURI, d.NewURI})
	}

	type edit documentEdit

	return json.Marshal(edit(d))
}
