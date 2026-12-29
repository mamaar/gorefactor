package refactor

import (
	"fmt"
	"go/ast"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/types"
)

// initializerUses returns a blocker for each deleted variable whose
// initializer does something, which would no longer happen.
func initializerUses(v *analysis.View, targets []deletionTarget) []types.Blocker {
	ws := v.Workspace

	var out []types.Blocker

	seen := make(map[*ast.ValueSpec]bool)

	for _, t := range targets {
		if t.symbol.Kind != types.VariableSymbol || t.field != nil {
			continue
		}

		var eval *evaluator

		ast.Inspect(t.node, func(n ast.Node) bool {
			spec, ok := n.(*ast.ValueSpec)
			if !ok || seen[spec] {
				return true
			}

			seen[spec] = true

			for _, value := range spec.Values {
				if eval == nil {
					var err error

					eval, err = newEvaluator(ws, t.file.Path, v.Parser)
					if err != nil {
						out = append(out, implicitUseBlocker(ws, t.symbol, analysis.ImplicitUse{
							Pos: value.Pos(), File: t.file, Reason: "its initializer cannot be checked: " + err.Error(),
						}))

						return false
					}
				}

				if call := eval.firstRun(value); call != nil {
					out = append(out, implicitUseBlocker(ws, t.symbol, analysis.ImplicitUse{
						Pos: call.Pos(), File: t.file,
						Reason: eval.text(call) + " may do something when " + t.symbol.Name + " is initialized, and would no longer run",
					}))

					break
				}
			}

			return false
		})
	}

	return out
}

// assemblyRef matches a symbol as assembly spells it, with the package before
// the middle dot and what may follow the name.
var assemblyRef = regexp.MustCompile(`([\pL\pN_.∕/"%-]*)·([\pL\pN_]+)(<>)?`)

// assemblyUses returns a blocker for each target that an assembly file of its
// folder names, and for each that one of another folder names by its path.
func assemblyUses(ws *types.Workspace, targets []deletionTarget) []types.Blocker {
	if ws.OtherFiles == nil {
		return nil
	}

	var out []types.Blocker

	unread := func(t deletionTarget, file string, err error) {
		out = append(out, types.Blocker{
			Symbol: t.symbol, File: file, Line: 1, Column: 1,
			Implicit: "cannot be read, and assembly may use " + t.symbol.Name + ": " + err.Error(),
		})
	}

	files := make(map[string][]string) // lines without comments, by path
	lines := func(file string) ([]string, error) {
		if found, ok := files[file]; ok {
			return found, nil
		}

		content, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}

		files[file] = strings.Split(withoutComments(string(content)), "\n")

		return files[file], nil
	}

	for _, t := range targets {
		// A method is not the assembly function of its name.
		if t.field != nil || t.symbol.Kind == types.MethodSymbol || strings.HasSuffix(t.file.Path, "_test.go") {
			continue
		}

		own := filepath.Dir(t.file.Path)
		importPath := packagePathToImportPath(ws, own)
		macros := assemblyMacros(t)

		dirs := []string{own}

		for dir := range ws.Packages {
			if dir != own {
				dirs = append(dirs, dir)
			}
		}

		slices.Sort(dirs[1:])

		use := func(file string, line int, text string) {
			out = append(out, types.Blocker{
				Symbol: t.symbol, File: file, Line: line, Column: 1, Context: strings.TrimSpace(text),
				Implicit: "assembly uses " + t.symbol.Name,
			})
		}

	search:
		for _, dir := range dirs {
			built, ignored, err := ws.OtherFiles(dir)
			if err != nil {
				unread(t, dir, err)
				break search
			}

			for _, file := range append(built, ignored...) {
				if !slices.Contains([]string{".s", ".S", ".sx", ".h"}, filepath.Ext(file)) {
					continue
				}

				if !filepath.IsAbs(file) {
					file = filepath.Join(dir, file)
				}

				found, err := lines(file)
				if err != nil {
					unread(t, file, err)
					break search
				}

				for n, text := range found {
					named := slices.ContainsFunc(assemblyRef.FindAllStringSubmatch(text, -1), func(m []string) bool {
						pkg := strings.ReplaceAll(m[1], "∕", "/")
						local := dir == own && (pkg == "" || pkg == `""`)

						return m[2] == t.symbol.Name && m[3] == "" && (local || pkg == importPath || path.Clean(pkg) == importPath)
					})

					if named || dir == own && macros != nil && macros.MatchString(text) {
						use(file, n+1, text)
						break search
					}
				}
			}
		}
	}

	return out
}

// refuseAssemblyUse returns an error naming where assembly uses or implements
// one of the functions or variables among symbols, which no longer links once
// that is renamed, moved or given another signature.
func refuseAssemblyUse(ws *types.Workspace, symbols []*types.Symbol) error {
	for _, sym := range symbols {
		if sym.Kind != types.FunctionSymbol && sym.Kind != types.VariableSymbol {
			continue
		}

		file, _, err := ws.FindFile(sym.File)
		if err != nil {
			return fmt.Errorf("look for assembly uses: %w", err)
		}

		for _, b := range assemblyUses(ws, []deletionTarget{{file: file, symbol: sym}}) {
			return &types.RefactorError{
				Type: types.InvalidOperation,
				Message: fmt.Sprintf("cannot change %s: %s at %s:%d, and the program would not link",
					sym.Name, b.Implicit, rootRelative(ws, b.File), b.Line),
			}
		}
	}

	return nil
}

// assemblyMacros matches what go_asm.h names a constant or a struct by, or nil.
func assemblyMacros(t deletionTarget) *regexp.Regexp {
	name := regexp.QuoteMeta(t.symbol.Name)

	switch t.symbol.Kind {
	case types.ConstantSymbol:
		return regexp.MustCompile(`(^|[^\pL\pN_·])const_` + name + `($|[^\pL\pN_])`)
	case types.TypeSymbol:
		members := []string{"_size"} // T__size

		ast.Inspect(t.node, func(n ast.Node) bool {
			if st, ok := n.(*ast.StructType); ok {
				for _, field := range st.Fields.List {
					for _, id := range field.Names {
						members = append(members, regexp.QuoteMeta(id.Name))
					}
				}
			}

			return true
		})

		return regexp.MustCompile(`(^|[^\pL\pN_·])` + name + `_(` + strings.Join(members, "|") + `)($|[^\pL\pN_])`)
	}

	return nil
}

var assemblyComment = regexp.MustCompile(`(?s)//[^\n]*|/\*.*?\*/`)

// withoutComments blanks the comments of src, keeping its lines.
func withoutComments(src string) string {
	return assemblyComment.ReplaceAllStringFunc(src, func(c string) string {
		return strings.Repeat("\n", strings.Count(c, "\n"))
	})
}
