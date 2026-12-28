package refactor

// A plan is verified with the files of one build configuration, so what it
// declares is also held against the files that configuration leaves out.

import (
	"go/ast"
	"maps"
	"path"
	"path/filepath"
	"slices"
	"strconv"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/types"
)

// refuseDeclaredInLeftOut refuses to declare name in file, as a method or field
// of the type receiver or else at package level, when a file that this
// configuration leaves out declares it and can be built with file.
func refuseDeclaredInLeftOut(ws *types.Workspace, file *types.File, receiver, name string) error {
	for _, base := range slices.Sorted(maps.Keys(file.Package.IgnoredFiles)) {
		other := file.Package.IgnoredFiles[base]
		if other.AST == nil || other.AST.Name.Name != file.AST.Name.Name {
			continue
		}

		var declared bool

		switch receiver {
		case "":
			declared = declaresTopLevel(other.AST, name) || importsAs(other.AST, name)
		default:
			declared = slices.ContainsFunc(other.AST.Decls, func(d ast.Decl) bool {
				fn, ok := d.(*ast.FuncDecl)

				return ok && fn.Name.Name == name && receiverTypeName(fn) == receiver
			})
		}

		if !declared || !analysis.CanBuildTogether(sourceOfFile(file), sourceOfFile(other)) {
			continue
		}

		what := name
		if receiver != "" {
			what = receiver + "." + name
		}

		return refuseGenerating("%s is declared in %s, which this build configuration leaves out",
			what, rootRelative(ws, other.Path))
	}

	return nil
}

func sourceOfFile(f *types.File) *analysis.SourceFile {
	return &analysis.SourceFile{
		Path: f.Path, Dir: filepath.Dir(f.Path), Name: filepath.Base(f.Path), Content: f.OriginalContent, AST: f.AST,
	}
}

// importsAs reports whether file imports a package as name.
func importsAs(file *ast.File, name string) bool {
	return slices.ContainsFunc(file.Imports, func(spec *ast.ImportSpec) bool {
		if spec.Name != nil {
			return spec.Name.Name == name
		}

		p, err := strconv.Unquote(spec.Path.Value)

		return err == nil && path.Base(p) == name
	})
}
