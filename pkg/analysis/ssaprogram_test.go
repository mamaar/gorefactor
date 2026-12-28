package analysis

import (
	"slices"
	"strings"
	"testing"

	"github.com/mamaar/gorefactor/pkg/types"
)

func buildSSA(t *testing.T, files map[string]string, includeTests bool) *SSAProgram {
	t.Helper()
	set, _ := loadSet(t, files)

	return buildViewSSA(t, set.Primary(), includeTests)
}

func buildViewSSA(t *testing.T, v *View, includeTests bool) *SSAProgram {
	t.Helper()
	v.Parser.EnsureAllTypeChecked(v.Workspace)

	pkgs := make([]*types.Package, 0, len(v.Workspace.Packages))
	for _, pkg := range v.Workspace.Packages {
		pkgs = append(pkgs, pkg)
	}

	p, err := BuildSSA(v.Workspace, pkgs, includeTests)
	if err != nil {
		t.Fatal(err)
	}

	return p
}

func ssaBody(p *SSAProgram, pkg, fn string) bool {
	for wp, sp := range p.Packages {
		if wp.Name == pkg {
			f := sp.Func(fn)
			return f != nil && len(f.Blocks) > 0
		}
	}

	return false
}

func TestBuildSSA_PackageWithTypeErrorIsBodilessAndTheRestIsBuilt(t *testing.T) {
	p := buildSSA(t, map[string]string{
		"bad/bad.go": "package bad\n\nfunc F() int { return \"x\" }\n",
		"use/use.go": "package use\n\nimport \"example.com/w/bad\"\n\nfunc G() int { return bad.F() }\n",
	}, false)

	if ssaBody(p, "bad", "F") {
		t.Error("the package with a type error has bodies")
	}

	if !ssaBody(p, "use", "G") {
		t.Error("its importer has none")
	}

	if len(p.Bodiless) != 1 || p.Bodiless[0].Package != "example.com/w/bad" || !strings.Contains(p.Bodiless[0].Reason, "type-checking") {
		t.Errorf("bodiless = %+v", p.Bodiless)
	}
}

func TestBuildSSA_PackageTheBuilderPanicsOnIsBodilessAndTheRestIsBuilt(t *testing.T) {
	p := buildSSA(t, map[string]string{
		"cg/cg.go":   "package cg\n\n// typedef int num;\nimport \"C\"\n\ntype S struct{ X C.num }\n\nfunc F() C.num { return 0 }\n",
		"mid/mid.go": "package mid\n\nimport \"example.com/w/cg\"\n\nfunc G(s *cg.S) any { y := cg.F(); s.X = y; if y == s.X { return s }; z := s.X + 1; return z }\n",
		"ok/ok.go":   "package ok\n\nfunc H() int { return 1 }\n",
	}, false)

	if !ssaBody(p, "ok", "H") {
		t.Error("the unrelated package has no bodies")
	}

	var names []string
	for _, b := range p.Bodiless {
		names = append(names, b.Package)
	}

	slices.Sort(names)

	if !slices.Equal(names, []string{"example.com/w/cg", "example.com/w/mid"}) {
		t.Errorf("bodiless = %+v", p.Bodiless)
	}
}

func TestBuildSSA_TestVariantsOnlyWithTests(t *testing.T) {
	files := map[string]string{
		"p/p.go":      "package p\n\nfunc F() {}\n",
		"p/p_test.go": "package p\n\nfunc helper() { F() }\n",
		"p/x_test.go": "package p_test\n\nimport (\n\t\"example.com/w/p\"\n\t\"example.com/w/q\"\n)\n\nfunc ext() { p.F(); q.G() }\n",
		"q/q.go":      "package q\n\nimport \"example.com/w/p\"\n\nfunc G() { p.F() }\n", // rechecked against the tests of p
	}

	if n := len(buildSSA(t, files, false).Tests); n != 0 {
		t.Errorf("%d test packages without tests", n)
	}

	if n := len(buildSSA(t, files, true).Tests); n != 2 {
		t.Errorf("%d test packages, want the in-package and the external one", n)
	}
}

func TestBuildSSA_FollowsTheBuildConfiguration(t *testing.T) {
	set, _ := loadSet(t, map[string]string{
		"p/a.go": "package p\n\nfunc Always() {}\n",
		"p/b.go": "//go:build special\n\npackage p\n\nfunc Special() {}\n",
	})

	if ssaBody(buildViewSSA(t, set.Primary(), false), "p", "Special") {
		t.Error("the primary configuration builds the tagged file")
	}

	if !ssaBody(buildViewSSA(t, viewWithTag(t, set, "special"), false), "p", "Special") {
		t.Error("the tagged configuration does not")
	}
}

func TestView_DerivedIsBuiltOncePerKeyUntilInvalidated(t *testing.T) {
	set, _ := loadSet(t, map[string]string{"p/a.go": "package p\n"})
	v := set.Primary()
	builds := 0
	get := func(key string) int {
		n, err := v.Derived(key, func() (any, error) {
			builds++
			return builds, nil
		})
		if err != nil {
			t.Fatal(err)
		}

		return n.(int)
	}

	if get("a") != 1 || get("a") != 1 || get("b") != 2 || get("a") != 1 {
		t.Errorf("%d builds for two keys", builds)
	}

	v.InvalidateReferenceIndex() // done by every tool that visits the views

	if get("a") != 1 {
		t.Error("dropped with the reference index, though no source changed")
	}

	v.InvalidateDerived()

	if get("a") != 3 {
		t.Error("kept after invalidation")
	}
}
