package suite_test

import (
	"slices"
	"strings"
	"testing"
)

// Two checks that find one thing report it once, and a directive may name either.
func TestAPlaceIsReportedOnce(t *testing.T) {
	sites := map[string]struct {
		body  string
		names []string // the check that reports, then the other
	}{
		"runes":   {"func f(s string) {\n\tfor _, r := range []rune(s) { LINE\n\t\t_ = r\n\t}\n}\n", []string{"S1029", "SA6003"}},
		"vartype": {"func f() {\n\tvar x int = 1 LINE\n\t_ = x\n}\n", []string{"QF1011", "ST1023"}},
		"replace": {"import \"strings\"\n\nfunc f(s string) string {\n\treturn strings.Replace(s, \"a\", \"b\", 0) LINE\n}\n", []string{"SA1018", "gocritic"}},
	}

	for site, tt := range sites {
		t.Run(site, func(t *testing.T) {
			lines := func(directive string) []string {
				src := "package a\n\n" + strings.Replace(tt.body, "LINE", directive, 1)
				dir := writeModule(t, map[string]string{"go.mod": "module example.com/m\n\ngo 1.24\n", "a.go": src})

				var got []string

				for f := range runnerFindings(t, dir) {
					if !strings.Contains(f, "unused") {
						got = append(got, f)
					}
				}

				return got
			}

			got := lines("")
			if len(got) != 1 || !strings.Contains(got[0], tt.names[0]) {
				t.Errorf("want one finding of %s, got %q", tt.names[0], got)
			}

			for _, name := range slices.Clone(tt.names) {
				if got := lines("//nolint:" + name); len(got) != 0 {
					t.Errorf("//nolint:%s leaves %q", name, got)
				}
			}
		})
	}
}
