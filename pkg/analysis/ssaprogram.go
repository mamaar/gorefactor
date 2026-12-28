package analysis

import (
	"cmp"
	"fmt"
	gotypes "go/types"
	"slices"

	"golang.org/x/tools/go/ssa"

	"github.com/mamaar/gorefactor/pkg/types"
)

// SSAProgram is the SSA form of workspace packages. Packages outside the
// workspace are part of it without function bodies.
type SSAProgram struct {
	Prog     *ssa.Program
	Packages map[*types.Package]*ssa.Package // without test files
	Created  []*ssa.Package                  // every copy of a workspace package, in the same order each time
	Tests    []*ssa.Package                  // packages compiled with their test files, and external test packages
	External []*gotypes.Package              // packages outside the workspace

	// Bodiless lists the workspace packages without function bodies, by path.
	Bodiless []BodilessPackage

	typeErr error // of the first package that does not type-check
}

// ssaUnit is a package to create in a program.
type ssaUnit struct {
	checked    *checkedPkg
	importable bool
	label      string         // as in BodilessPackage
	source     *types.Package // of a production package
	tests      bool           // holds test files
}

// BuildSSA builds the SSA form of pkgs, which must include every workspace
// package they import, and with includeTests of their test files. The packages
// of ws must be type-checked. A package that does not type-check, or that the
// SSA builder cannot handle, is left without bodies.
func BuildSSA(ws *types.Workspace, pkgs []*types.Package, includeTests bool) (*SSAProgram, error) {
	sc := newSourceChecker(ws)

	units, err := ssaUnits(sc, pkgs, includeTests)
	if err != nil {
		return nil, fmt.Errorf("build SSA: %w", err)
	}

	for {
		p, failed, reason := buildUnits(ws, units)
		if failed == nil {
			p.Bodiless = sc.bodiless
			slices.SortFunc(p.Bodiless, func(a, b BodilessPackage) int { return cmp.Compare(a.Package, b.Package) })

			return p, nil
		}

		if failed.checked.files == nil {
			return nil, fmt.Errorf("build SSA of %s: %s", failed.label, reason)
		}

		failed.checked.files, failed.checked.info, failed.checked.bodiless = nil, nil, reason
		sc.report(failed.label, reason)
	}
}

func ssaUnits(sc *sourceChecker, pkgs []*types.Package, includeTests bool) ([]*ssaUnit, error) {
	pkgs = slices.Clone(pkgs)
	slices.SortFunc(pkgs, func(a, b *types.Package) int { return cmp.Compare(a.Path, b.Path) })

	var units []*ssaUnit

	for _, pkg := range pkgs {
		c, err := sc.production(pkg)
		if err != nil {
			return nil, err
		}

		units = append(units, &ssaUnit{checked: c, importable: true, label: pkg.ImportPath, source: pkg})

		if !includeTests {
			continue
		}

		t := sc.withTests(pkg)
		if t != nil {
			units = append(units, &ssaUnit{checked: t, tests: true, label: pkg.ImportPath + " [tests]"})
		}

		x, rebuilt := sc.externalTests(pkg)
		if x != nil {
			units = append(units, &ssaUnit{checked: x, tests: true, label: pkg.ImportPath + " [xtests]"})
		}

		for _, r := range rebuilt {
			units = append(units, &ssaUnit{checked: r, label: r.pkg.Path() + " [for tests of " + pkg.ImportPath + "]"})
		}
	}

	return units, nil
}

// buildUnits builds a program of units. When the builder panics on one, that
// unit is returned with the reason and there is no program.
func buildUnits(ws *types.Workspace, units []*ssaUnit) (p *SSAProgram, failed *ssaUnit, reason string) {
	var current *ssaUnit

	defer func() {
		r := recover()
		if r != nil {
			p, failed, reason = nil, current, fmt.Sprintf("SSA construction panicked: %v", r)
		}
	}()

	// The panic of a package built in parallel could not be recovered here.
	prog := ssa.NewProgram(ws.FileSet, ssa.InstantiateGenerics|ssa.BuildSerially)
	p = &SSAProgram{Prog: prog, Packages: make(map[*types.Package]*ssa.Package)}
	created := make(map[*gotypes.Package]bool)
	built := make([]*ssa.Package, len(units))
	p.Created = built

	for i, u := range units {
		current = u
		created[u.checked.pkg] = true
		built[i] = prog.CreatePackage(u.checked.pkg, u.checked.files, u.checked.info, u.importable)

		if u.tests {
			p.Tests = append(p.Tests, built[i])
		}

		if u.source != nil {
			p.Packages[u.source] = built[i]
		}

		p.typeErr = cmp.Or(p.typeErr, u.checked.err)
	}

	p.External = createImports(prog, created)

	for i, u := range units {
		current = u

		built[i].Build()
	}

	return p, nil, ""
}
