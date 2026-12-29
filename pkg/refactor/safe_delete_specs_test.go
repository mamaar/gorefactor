package refactor

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/mamaar/gorefactor/pkg/types"
)

func TestSafeDeleteWithBlockers_RefusesToTakeMoreThanIsAsked(t *testing.T) {
	cases := []struct {
		name, decl, symbol, refused string
	}{
		{"one of two names", "var a, b int\n\nvar _ = b\n", "a", "declared together"},
		{"a name beside the blank one", "var a, _ = 1, 2\n", "a", ""},
		{"a constant that later ones count from", "const (\n\ta = iota\n\tb\n\tc\n)\n", "b", "values of the constants after it"},
		{"a constant whose value later ones repeat", "const (\n\ta = 1\n\tb\n)\n", "a", "values of the constants after it"},
		{"the last counted constant", "const (\n\ta = iota\n\tb\n)\n", "b", ""},
		{"a repeated constant", "const (\n\ta = 1\n\tb\n\tc\n)\n", "b", ""},
		{"a variable before one without a value", "var (\n\ta = 1\n\tb int\n)\n", "a", ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			eng, dir := loadConfigsEngine(t, map[string]string{"p/p.go": "package p\n\n" + tc.decl})

			_, _, err := eng.SafeDeleteWithBlockers(types.SafeDeleteRequest{Symbol: tc.symbol, SourceFile: filepath.Join(dir, "p/p.go")})
			switch {
			case tc.refused == "" && err != nil:
				t.Error(err)
			case tc.refused != "" && (err == nil || !strings.Contains(err.Error(), tc.refused)):
				t.Errorf("err = %v, want one saying %q", err, tc.refused)
			}
		})
	}
}
