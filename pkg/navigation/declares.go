package navigation

import "go/ast"

// MethodDecls returns the declarations of methods called name in the modules
// that are searched. It reads the syntax alone.
func (s *Snapshot) MethodDecls(name string) []*ast.FuncDecl {
	var out []*ast.FuncDecl

	for _, m := range s.n.modules {
		tree := m.set.Sources()
		for _, dir := range tree.Dirs() {
			for _, f := range tree.Dir(dir) {
				if f.AST == nil {
					continue
				}

				for _, d := range f.AST.Decls {
					fn, ok := d.(*ast.FuncDecl)
					if ok && fn.Recv != nil && fn.Name.Name == name {
						out = append(out, fn)
					}
				}
			}
		}
	}

	return out
}
