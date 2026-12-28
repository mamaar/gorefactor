package refactor

import (
	gotypes "go/types"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/types"
)

// addInstances adds the instances of the workspace's generic types that its
// code has: an instance can implement what its generic type does not.
func (s *ifaceSurvey) addInstances(ws *types.Workspace) {
	inWorkspace := workspacePkgPredicate(ws)
	seen := make(map[gotypes.Type]bool)

	var add func(gotypes.Type)

	add = func(t gotypes.Type) {
		if t == nil || seen[t] {
			return
		}

		seen[t] = true

		switch t := t.(type) {
		case *gotypes.Alias:
			add(gotypes.Unalias(t))
		case *gotypes.Named:
			if t.TypeArgs().Len() == 0 {
				return
			}

			for arg := range t.TypeArgs().Types() {
				add(arg)
			}

			if t.Obj().Pkg() == nil || !inWorkspace(t.Obj().Pkg()) {
				return
			}

			id := analysis.ObjectIDOf(t.Obj())
			s.views[id] = append(s.views[id], t)

			iface, ok := asInterfaceType(t)
			if ok {
				s.workspace = append(s.workspace, ifaceCandidate{named: t, iface: iface})
			} else {
				s.impls = append(s.impls, t)
			}
		case *gotypes.Map:
			add(t.Key())
			add(t.Elem())
		case interface{ Elem() gotypes.Type }: // pointers, slices, arrays and channels
			add(t.Elem())
		case *gotypes.Tuple:
			for v := range t.Variables() {
				add(v.Type())
			}
		case *gotypes.Signature:
			add(t.Params())
			add(t.Results())
		}
	}

	for _, pkg := range ws.Packages {
		for _, info := range []*gotypes.Info{pkg.TypesInfo, pkg.ExternalTestTypesInfo} {
			if info == nil {
				continue
			}

			for _, tv := range info.Types {
				add(tv.Type)
			}

			for _, inst := range info.Instances {
				add(inst.Type)
			}
		}
	}
}
