package lsp

import (
	"math/rand/v2"
	"slices"
	"testing"
)

func TestDiffLines_TurnsOneTextIntoTheOtherWithTheFewestLines(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2))
	text := func(most int) []string {
		out := make([]string, random.IntN(most))
		for i := range out {
			out[i] = string(rune('a' + random.IntN(4)))
		}

		return out
	}

	check := func(a, b []string) (changed int) {
		t.Helper()

		var got []string

		at := 0
		for i, h := range diffLines(a, b) {
			if i > 0 && h.from == at {
				t.Fatalf("%q to %q: hunk %+v touches the one before", a, b, h)
			}

			got = append(append(got, a[at:h.from]...), b[h.to:h.toEnd]...)
			at = h.fromEnd
			changed += h.fromEnd - h.from + h.toEnd - h.to
		}

		got = append(got, a[at:]...)
		if !slices.Equal(got, b) {
			t.Fatalf("%q to %q: got %q", a, b, got)
		}

		return changed
	}

	for range 5000 {
		a, b := text(12), text(12)

		if changed, want := check(a, b), len(a)+len(b)-2*commonLines(a, b); changed != want {
			t.Fatalf("%q to %q: %d lines changed, want %d", a, b, changed, want)
		}
	}

	// Further apart than it looks.
	check(text(5*maxDiff), text(5*maxDiff))
}

// commonLines is the length of the longest common subsequence, by definition.
func commonLines(a, b []string) int {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}

	if a[0] == b[0] {
		return 1 + commonLines(a[1:], b[1:])
	}

	return max(commonLines(a[1:], b), commonLines(a, b[1:]))
}
