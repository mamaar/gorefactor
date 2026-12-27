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
