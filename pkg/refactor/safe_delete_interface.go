package refactor

import (
	"bytes"
	"cmp"
	"fmt"
	"go/ast"
	"go/token"
	gotypes "go/types"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/types"
)

// propagatedSymbols returns the methods that go with the method sym: the
// workspace interface methods it satisfies, the implementations of those, and
// so on, sym included. It refuses a symbol that is not a method and a method
// that satisfies an interface outside the workspace.
func propagatedSymbols(ws *types.Workspace, sym *types.Symbol) ([]*types.Symbol, error) {
	key, ok := symbolKeyOf(sym)
	if sym.Kind != types.MethodSymbol || !ok {
		return nil, &types.RefactorError{
			Type:    types.InvalidOperation,
			Message: fmt.Sprintf("cannot propagate the deletion of %s: propagate applies to methods only", sym.Name),
		}
	}

	pkg := resolveSymbolPackage(ws, sym)
	if pkg == nil {
		return nil, fmt.Errorf("propagated symbols: package of %s not found", sym.Name)
	}

	seed, err := methodObject(pkg, findFileByPath(pkg, sym.File), key.Recv, sym.Name)
	if err != nil {
		return nil, err
	}

	members, err := methodClosure(surveyInterfaces(ws), seed, func(f *gotypes.Func, ext ifaceCandidate) error {
		return externalInterfaceError("delete", f, ext)
	})
	if err != nil {
		return nil, fmt.Errorf("propagated symbols: %w", err)
	}

	symbols := make([]*types.Symbol, len(members))

	for i, m := range members {
		err := stdMethodError("delete", m)
		if err != nil {
			return nil, err
		}

		symbols[i], err = memberSymbol(ws, m)
		if err != nil {
			return nil, err
		}
	}

	return symbols, nil
}

// deletedNodes returns the declarations targets cut.
func deletedNodes(targets []deletionTarget) map[ast.Node]bool {
	deleted := make(map[ast.Node]bool, len(targets))
	for _, t := range targets {
		deleted[t.node] = true
	}

	return deleted
}

// isInterfaceMethod reports whether t is a method declared in an interface.
func (t deletionTarget) isInterfaceMethod() bool {
	return t.symbol.Kind == types.MethodSymbol && t.field != nil
}

// assertionUses returns, for each interface method among targets, a blocker at
// the first type assertion or type switch case outside targets that names an
// interface with the method.
func assertionUses(ws *types.Workspace, targets []deletionTarget) []types.Blocker {
	var out []types.Blocker

	var asserts map[token.Pos]analysis.ImplicitUse

	for _, t := range targets {
		if !t.isInterfaceMethod() {
			continue
		}

		if asserts == nil {
			asserts = analysis.InterfaceAssertions(ws, deletedNodes(targets))
		}

		use, ok := asserts[t.symbol.Position]
		if ok {
			out = append(out, implicitUseBlocker(ws, t.symbol, use))
		}
	}

	return out
}

// packagesLosingMembers returns the packages that declare an interface method
// or a struct field among targets and every workspace package that depends on
// one of them, which can break without naming the member.
func packagesLosingMembers(ws *types.Workspace, targets []deletionTarget) []*types.Package {
	var out []*types.Package

	for _, t := range targets {
		pkg := findPackageForFile(ws, t.file.Path)
		if !(t.isInterfaceMethod() || t.field != nil) || pkg == nil {
			continue
		}

		for _, p := range append([]*types.Package{pkg}, dependentsOf(ws, pkg)...) {
			if !slices.Contains(out, p) {
				out = append(out, p)
			}
		}
	}

	return out
}

// dependentsOf returns the workspace packages that import pkg, directly or
// through other packages, tests and external tests included.
func dependentsOf(ws *types.Workspace, pkg *types.Package) []*types.Package {
	byImport := packagesByImportPath(ws)

	var out []*types.Package

	for _, g := range groupsSeeing(ws, pkg) {
		p := byImport[strings.TrimSuffix(g.path, "_test")]
		if p != nil && p != pkg && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}

	return out
}

// typeErrorPos splits a type error into file, line, column and message.
var typeErrorPos = regexp.MustCompile(`^(.+?):(\d+):(\d+): (.*)$`)

// recordTypeErrors keeps the new type errors of plan, as checked in v, to list
// them when the delete is forced or confirmed: the first maxListedBlockers of
// each directory and a site that counts the rest. Only those are mapped back to
// the lines they have before the plan, which costs a file's worth each.
func (p *safeDeletePlanner) recordTypeErrors(v *analysis.View, plan *types.RefactoringPlan, result *TypeCheckResult) {
	if p.typeSites == nil {
		p.typeSites = make(map[*analysis.View][]types.SkippedSite)
		p.typeLeft = make(map[*analysis.View]map[string]int)
	}

	p.typeSites[v] = nil

	type found struct {
		text      string
		file      string
		line, col int
	}

	var errs []found

	for _, e := range result.NewErrors {
		m := typeErrorPos.FindStringSubmatch(e)
		if m == nil {
			errs = append(errs, found{text: e})
			continue
		}

		line, _ := strconv.Atoi(m[2])
		col, _ := strconv.Atoi(m[3])
		errs = append(errs, found{text: e, file: m[1], line: line, col: col})
	}

	slices.SortStableFunc(errs, func(a, b found) int {
		return cmp.Or(cmp.Compare(a.file, b.file), cmp.Compare(a.line, b.line), cmp.Compare(a.col, b.col))
	})

	kept := make(map[string]int)
	left := make(map[string]int)

	for _, e := range errs {
		dir := filepath.Dir(e.file)
		if kept[dir] == maxListedBlockers {
			left[dir]++
			continue
		}

		kept[dir]++

		file, line, msg := originalTypeError(v.Workspace, plan, e.text)
		p.typeSites[v] = append(p.typeSites[v], types.SkippedSite{File: file, Line: line, Reason: "type error after the deletion: " + msg})
	}

	p.typeLeft[v] = left
}

// typeErrorSites returns the type errors the latest plans would cause, as
// skipped sites: the first maxListedBlockers of each directory over all views
// and a site that counts the rest.
func (p *safeDeletePlanner) typeErrorSites() []types.SkippedSite {
	var all []types.SkippedSite

	for _, sites := range p.typeSites {
		all = append(all, sites...)
	}

	slices.SortFunc(all, func(a, b types.SkippedSite) int {
		return cmp.Or(cmp.Compare(a.File, b.File), cmp.Compare(a.Line, b.Line), cmp.Compare(a.Reason, b.Reason))
	})

	left := make(map[string]int)

	for _, counts := range p.typeLeft {
		for dir, n := range counts {
			left[dir] += n
		}
	}

	var out []types.SkippedSite

	kept := make(map[string]int)

	for _, s := range slices.Compact(all) {
		dir := filepath.Dir(s.File)
		if kept[dir] == maxListedBlockers {
			left[dir]++
			continue
		}

		kept[dir]++

		out = append(out, s)
	}

	for _, dir := range slices.Sorted(maps.Keys(left)) {
		if left[dir] > 0 {
			out = append(out, types.SkippedSite{File: dir, Reason: fmt.Sprintf("type error after the deletion: %d more in this package are not listed", left[dir])})
		}
	}

	return out
}

// typeErrorBlockers returns the type errors the latest plans would cause, as
// blockers.
func (p *safeDeletePlanner) typeErrorBlockers() []types.Blocker {
	var out []types.Blocker

	for _, site := range p.typeErrorSites() {
		out = append(out, types.Blocker{Reference: types.Reference{File: site.File, Line: site.Line}, Implicit: site.Reason})
	}

	return out
}

// withTypeErrors appends to blockers the type errors the latest plans would
// cause that are not at a file and line it has a blocker at.
func (p *safeDeletePlanner) withTypeErrors(blockers []types.Blocker) []types.Blocker {
	for _, b := range p.typeErrorBlockers() {
		if !slices.ContainsFunc(blockers, func(o types.Blocker) bool { return o.File == b.File && o.Line == b.Line }) {
			blockers = append(blockers, b)
		}
	}

	return blockers
}

// originalTypeError splits the type error e of the files with plan applied
// into file, line and message, with the line the error's code has before it.
// An error in code the plan wrote keeps its line in the edited file.
func originalTypeError(ws *types.Workspace, plan *types.RefactoringPlan, e string) (file string, line int, msg string) {
	m := typeErrorPos.FindStringSubmatch(e)
	if m == nil {
		return "", 0, e
	}

	file, msg = m[1], m[4]
	line, _ = strconv.Atoi(m[2])
	col, _ := strconv.Atoi(m[3])

	f, _, err := ws.FindFile(file)
	if err != nil {
		return file, line, msg
	}

	changes := slices.DeleteFunc(slices.Clone(plan.Changes), func(c types.Change) bool { return c.File != file })

	edited, err := NewSerializer().ApplyChangesToContent(f.OriginalContent, changes)
	if err != nil {
		return file, line, msg
	}

	offset := 0
	for range line - 1 {
		offset += bytes.IndexByte(edited[offset:], '\n') + 1
	}

	before, ok := offsetBefore(changes, unusedName{file: file, offset: offset + col - 1})
	if !ok {
		return file, line, msg
	}

	return file, 1 + bytes.Count(f.OriginalContent[:before], []byte("\n")), msg
}

// withNewSites appends the sites that are not at a file and line sites has one at.
func withNewSites(sites, more []types.SkippedSite) []types.SkippedSite {
	for _, m := range more {
		if !slices.ContainsFunc(sites, func(s types.SkippedSite) bool { return s.File == m.File && s.Line == m.Line }) {
			sites = append(sites, m)
		}
	}

	return sites
}
