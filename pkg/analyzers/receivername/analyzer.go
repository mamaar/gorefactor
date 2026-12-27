// Package receivername finds methods whose receiver is named differently than
// in the other methods of the type.
package receivername

import (
	"go/ast"
	"go/types"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/mamaar/gorefactor/pkg/analyzers/signatures"
	"github.com/mamaar/gorefactor/pkg/analyzers/suppress"
)

// Analyzer reports receiver names that differ from the type's most common one.
var Analyzer = &analysis.Analyzer{
	Name:     "receivername",
	Doc:      "detects receiver names that differ between the methods of a type",
	Requires: []*analysis.Analyzer{suppress.Analyzer},
	Run:      run,
}

type method struct {
	decl     *ast.FuncDecl
	recv     *ast.Ident
	inTest   bool
	optedOut bool // by //nolint: it neither counts nor is reported
}

func run(pass *analysis.Pass) (any, error) {
	var owners []*types.TypeName

	methods := make(map[*types.TypeName][]method)

	for _, file := range pass.Files {
		inTest := strings.HasSuffix(pass.Fset.File(file.FileStart).Name(), "_test.go")

		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || len(fn.Recv.List[0].Names) == 0 {
				continue
			}

			recv := fn.Recv.List[0].Names[0]
			if recv.Name == "_" {
				continue
			}

			owner := signatures.Owner(pass.TypesInfo.Defs[fn.Name].(*types.Func)).Obj()
			if methods[owner] == nil {
				owners = append(owners, owner)
			}

			methods[owner] = append(methods[owner], method{fn, recv, inTest, suppress.Covered(pass, recv.Pos())})
		}
	}

	for _, owner := range owners {
		want := commonName(methods[owner])

		for _, m := range methods[owner] {
			if want != "" && m.recv.Name != want && !suppress.At(pass, m.recv.Pos()) {
				report(pass, owner, m, want)
			}
		}
	}

	return nil, nil //nolint:nilnil // an analyzer without a result
}

// commonName returns the name most methods use, the first one on a tie. Methods
// in test files count only if there are no others: the package is also analyzed
// without them, and both runs must agree. It returns "" if all opted out.
func commonName(methods []method) string {
	counts := make(map[string]int)

	for _, m := range methods {
		if !m.inTest && !m.optedOut {
			counts[m.recv.Name]++
		}
	}

	if len(counts) == 0 {
		for _, m := range methods {
			if !m.optedOut {
				counts[m.recv.Name]++
			}
		}
	}

	best := ""

	for _, m := range methods {
		if counts[m.recv.Name] > counts[best] {
			best = m.recv.Name
		}
	}

	return best
}

func report(pass *analysis.Pass, owner *types.TypeName, m method, want string) {
	d := analysis.Diagnostic{
		Pos: m.recv.Pos(),
		End: m.recv.End(),
		Message: "receiver " + m.recv.Name + " of " + owner.Name() + "." + m.decl.Name.Name +
			" should be " + want + ", as in the other methods of " + owner.Name(),
	}

	edits := renameEdits(pass.TypesInfo, m, want)
	if edits != nil {
		d.SuggestedFixes = []analysis.SuggestedFix{{Message: "Rename the receiver to " + want, TextEdits: edits}}
	}

	pass.Report(d)
}

// renameEdits renames the receiver of m to want, or returns nil if want already
// means something in the method.
func renameEdits(info *types.Info, m method, want string) []analysis.TextEdit {
	recv := info.Defs[m.recv]
	taken := false

	var edits []analysis.TextEdit

	ast.Inspect(m.decl, func(n ast.Node) bool {
		id, ok := n.(*ast.Ident)
		if !ok {
			return true
		}

		obj := info.ObjectOf(id)
		if obj == recv && recv != nil {
			edits = append(edits, analysis.TextEdit{Pos: id.Pos(), End: id.End(), NewText: []byte(want)})
		}

		if id.Name == want && !isMember(obj) {
			taken = true
		}

		return true
	})

	if taken {
		return nil
	}

	return edits
}

// isMember reports whether obj is a field or method, whose name is out of the
// way of a variable.
func isMember(obj types.Object) bool {
	switch obj := obj.(type) {
	case *types.Var:
		return obj.IsField()
	case *types.Func:
		return obj.Signature().Recv() != nil
	}

	return false
}
