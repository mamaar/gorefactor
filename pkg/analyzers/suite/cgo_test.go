package suite_test

import (
	"go/build"
	"slices"
	"strings"
	"testing"
)

// cgocall reports in the source file, which the command's passes do not get.
func TestCgocallHonoursNolint(t *testing.T) {
	if !build.Default.CgoEnabled {
		t.Skip("cgo is off")
	}

	dir := writeModule(t, map[string]string{
		"go.mod": "module example.com/c\n\ngo 1.24\n",
		"c.go": `package c

// void take(void *p) {}
import "C"

import "unsafe"

func bare(p []int) { C.take(unsafe.Pointer(&p)) }

func named(p []int) {
	C.take(unsafe.Pointer(&p)) //nolint:govet
}

//nolint:cgocall
func above(p []int) { C.take(unsafe.Pointer(&p)) }
`,
	})

	var lines []string

	for f := range standardFindings(t, dir) {
		if strings.Contains(f, "cgocall") {
			lines = append(lines, strings.Split(f, ":")[1])
		}
	}

	if !slices.Equal(lines, []string{"8"}) {
		t.Errorf("cgocall reports lines %v, want only 8", lines)
	}
}

// Under Run, what C declares has no type, and no type error says so.
func TestRunnerSkipsCgoPackagesWhereTypesAreNeeded(t *testing.T) {
	if !build.Default.CgoEnabled {
		t.Skip("cgo is off")
	}

	dir := writeModule(t, map[string]string{
		"go.mod": "module example.com/c\n\ngo 1.24\n",
		"c/c.go": `package c

// static int one(void) { return 1; }
// static double dd(void) { return 1; }
// typedef struct { int arr[3]; } s;
// static s* mkp(void) { static s v; return &v; }
import "C"

func Count(limit int) int {
	n := 0
	for i := 0; i < limit; i++ {
		n += int(C.one())
	}

	return n
}

func Same() bool { return C.dd() == C.dd() }

func NonNeg() bool { return C.one() >= 0 }

func Walk() {
	for _, x := range C.mkp().arr {
		_ = x

		return
	}
}

func Loud(loud bool) {}
`,
		"p/p.go": "package p\n\nfunc F(n int) {\n\tfor i := 0; i < n; i++ {\n\t}\n}\n",
	})

	var got []string

	for f := range runnerFindings(t, dir) {
		file, rest, _ := strings.Cut(strings.TrimPrefix(f, dir+"/"), ":")
		got = append(got, file+" "+strings.Split(rest, ": ")[1])
	}

	// Our own analyzers that do not run despite errors read cgo files all the same.
	for _, want := range []string{"c/c.go boolparam", "c/c.go unusedexport", "c/c.go unusedparam", "p/p.go intrange"} {
		if !slices.Contains(got, want) {
			t.Errorf("no %q in %q", want, got)
		}
	}

	if slices.Contains(got, "c/c.go intrange") {
		t.Errorf("intrange judges a cgo package: %q", got)
	}
}
