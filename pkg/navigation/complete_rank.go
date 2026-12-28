package navigation

import (
	"cmp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// How well a candidate fits what is asked for, the best first.
const (
	fitsExactly = iota // a value of the type, or what the syntax calls for
	fitsCalled         // gives one when called
	fitsUnknown        // nothing says
	fitsPoorly         // of another type
	fitsNot            // cannot stand there
)

// Where a candidate comes from, the nearest first. Each block of locals is one
// further than the one inside it.
const (
	ofKey      = -1 // a field of the literal being written
	ofLocal    = 0
	ofKeyword  = 60
	ofLiteral  = 80
	ofPackage  = 100
	ofImport   = 110
	ofUniverse = 120
	ofOther    = 200 // of a package the file does not import
)

// candidate is a completion with what orders it.
type candidate struct {
	Completion

	builtin  bool // a predeclared function
	partial  int  // 1 unless its name is what was typed
	fit      int
	named    int // how like the name of what it goes into it is: 2, 1 or 0
	here     int // uses with the same operand in the file
	alike    int // uses with an operand written the same, in the package
	distance int
	later    int // the offset of a local's declaration, the later the nearer
	used     int // uses of the name in the package
	quality  int // of the match, the best first
}

// matchTyped reports how well name matches what was typed, the best first, and
// whether it does at all.
func matchTyped(name, typed string) (quality int, ok bool) {
	switch {
	case strings.HasPrefix(name, typed):
		return 0, true
	case len(name) >= len(typed) && strings.EqualFold(name[:len(typed)], typed):
		return 1, true
	}

	// The letters in their order, the first at the start of a word.
	rest := typed
	first, size := utf8.DecodeRuneInString(rest)
	started := false
	previous := rune(0)

	for _, r := range name {
		if !started {
			startsWord := previous == 0 || previous == '_' || unicode.IsUpper(r) && !unicode.IsUpper(previous)
			if startsWord && unicode.ToLower(r) == unicode.ToLower(first) {
				started, rest = true, rest[size:]
			}
		} else if len(rest) > 0 {
			next, n := utf8.DecodeRuneInString(rest)
			if unicode.ToLower(r) == unicode.ToLower(next) {
				rest = rest[n:]
			}
		}

		previous = r
	}

	return 2, started && rest == ""
}

// likeness says how like hint name is.
func likeness(name, hint string) int {
	if len(hint) < 2 || len(name) < 2 {
		return 0
	}

	name, hint = strings.ToLower(name), strings.ToLower(hint)

	switch {
	case name == hint:
		return 2
	case strings.HasSuffix(name, hint) || strings.HasSuffix(hint, name) ||
		strings.TrimSuffix(hint, "s") == name || strings.TrimSuffix(name, "s") == hint:
		return 1
	}

	return 0
}

func compareCandidates(a, b candidate) int {
	// Letters scattered over a name are a weaker sign than any of the rest.
	scattered := func(c candidate) int { return c.quality / 2 }

	return cmp.Or(
		cmp.Compare(scattered(a), scattered(b)),
		cmp.Compare(a.partial, b.partial),
		cmp.Compare(a.fit, b.fit),
		cmp.Compare(b.named, a.named),
		cmp.Compare(b.here, a.here),
		cmp.Compare(a.distance, b.distance),
		cmp.Compare(b.alike, a.alike),
		cmp.Compare(a.quality, b.quality),
		cmp.Compare(b.later, a.later),
		cmp.Compare(b.used, a.used),
		strings.Compare(a.Label, b.Label),
	)
}

// add takes c in if its name matches what was typed.
func (q *completion) add(name string, c candidate) {
	quality, ok := matchTyped(name, q.prefix)
	if !ok {
		return
	}

	c.quality = quality

	// Accepting a name typed in full must not change it. No line ends in a
	// predeclared function, so new may be the start of newConfig.
	if name != q.prefix || c.builtin {
		c.partial = 1
	}

	if c.Label == "" {
		c.Label = name
	}

	if c.Text == "" {
		c.Text = name
	}

	c.Start = q.start
	q.candidates = append(q.candidates, c)
}

// list returns the candidates in their order, cut to size.
func (q *completion) list() *Completions {
	slices.SortStableFunc(q.candidates, compareCandidates)

	out := &Completions{Offset: q.offset, End: q.end, Incomplete: q.incomplete}

	if len(q.candidates) > maxCompletions {
		q.candidates, out.Incomplete = q.candidates[:maxCompletions], true
	}

	for _, c := range q.candidates {
		out.Items = append(out.Items, c.Completion)
	}

	return out
}
