package lsp

// hunk is lines from to fromEnd, to be replaced by lines to to toEnd of another text.
type hunk struct{ from, fromEnd, to, toEnd int }

// maxDiff bounds the lines added and removed that diffLines looks for, and with
// them its memory. Texts further apart differ in one hunk.
const maxDiff = 1000

// diffLines returns the fewest changes that turn a into b, by Myers' algorithm.
func diffLines(a, b []string) []hunk {
	start := 0
	for start < len(a) && start < len(b) && a[start] == b[start] {
		start++
	}

	end := 0
	for end < len(a)-start && end < len(b)-start && a[len(a)-1-end] == b[len(b)-1-end] {
		end++
	}

	whole := hunk{start, len(a) - end, start, len(b) - end}
	a, b = a[start:len(a)-end], b[start:len(b)-end]

	if len(a) == 0 && len(b) == 0 {
		return nil
	}

	rounds, ok := reach(a, b)
	if !ok {
		return []hunk{whole}
	}

	// Walk back from the end: in each round one line was removed or added, and
	// lines alike followed.
	steps := make([]hunk, len(rounds)-1)

	x, y := len(a), len(b)
	for d := len(rounds) - 1; d > 0; d-- {
		k := x - y

		if added(rounds[d-1], d, k) {
			x = rounds[d-1][k+1+maxDiff]
			y = x - (k + 1)
			steps[d-1] = hunk{x, x, y, y + 1}
		} else {
			x = rounds[d-1][k-1+maxDiff]
			y = x - (k - 1)
			steps[d-1] = hunk{x, x + 1, y, y}
		}
	}

	return joined(steps, start)
}

// added reports whether round d gets furthest on diagonal k by adding a line,
// from diagonal k+1, and not by removing one.
func added(last []int, d, k int) bool {
	return k == -d || k != d && last[k-1+maxDiff] < last[k+1+maxDiff]
}

// reach returns how far down a each diagonal gets with 0, 1, 2... changes, until
// both texts are used up.
func reach(a, b []string) (rounds [][]int, ok bool) {
	for d := range maxDiff {
		round := make([]int, 2*maxDiff+1)

		for k := -d; k <= d; k += 2 {
			x := 0

			switch {
			case d == 0:
			case added(rounds[d-1], d, k):
				x = rounds[d-1][k+1+maxDiff]
			default:
				x = rounds[d-1][k-1+maxDiff] + 1
			}

			for x < len(a) && x-k < len(b) && a[x] == b[x-k] {
				x++
			}

			round[k+maxDiff] = x

			if x >= len(a) && x-k >= len(b) {
				return append(rounds, round), true
			}
		}

		rounds = append(rounds, round)
	}

	return nil, false
}

// joined returns steps with those that touch as one, moved down by the lines
// before them.
func joined(steps []hunk, by int) []hunk {
	var out []hunk

	for _, h := range steps {
		h = hunk{h.from + by, h.fromEnd + by, h.to + by, h.toEnd + by}

		if n := len(out); n > 0 && out[n-1].fromEnd == h.from && out[n-1].toEnd == h.to {
			out[n-1].fromEnd, out[n-1].toEnd = h.fromEnd, h.toEnd
			continue
		}

		out = append(out, h)
	}

	return out
}
