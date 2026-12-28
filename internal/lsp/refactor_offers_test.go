package lsp

import (
	"path/filepath"
	"slices"
	"testing"
)

func TestServe_ActionsThePlannerWouldRefuseAreNotOffered(t *testing.T) {
	const (
		remove   = "refactor.rewrite.removeParam"
		variable = "refactor.inline.variable"
		call     = "refactor.inline.call"
		iface    = "refactor.extract.interface"
	)

	cases := []struct {
		name, kind, src string
		offered         bool
	}{
		{"a used parameter passed a variable", remove, "func f(|a int) int { return a }\n\nfunc g(n int) { f(n) }\n", false},
		{"a used parameter passed two constants", remove, "func f(|a int) int { return a }\n\nfunc g() { f(1); f(2) }\n", false},
		{"a used parameter passed one constant", remove, "func f(|a int) int { return a }\n\nfunc g() { f(1); f(1) }\n", true},
		{"a parameter only handed on", remove, "func f(|a, n int) {\n\tif n > 0 {\n\t\tf(a, n-1)\n\t}\n}\n", true},
		{"a function used as a value", remove, "func f(|a int) {}\n\nvar g = f\n", false},

		{"a variable assigned again", variable, "func f() {\n\tx := 1\n\tx = 2\n\tprintln(|x)\n}\n", false},
		{"a variable whose address is taken", variable, "func f() {\n\tx := 1\n\tprintln(&|x)\n}\n", false},
		{"a call used twice", variable, "func g() int { return 1 }\n\nfunc f() {\n\tx := g()\n\tprintln(|x, x)\n}\n", false},
		{"a call used later", variable, "func g() int { return 1 }\n\nfunc f() {\n\tx := g()\n\tprintln()\n\tprintln(|x)\n}\n", false},
		{"a call used next", variable, "func g() int { return 1 }\n\nfunc f() {\n\tx := g()\n\tprintln(|x)\n}\n", true},
		{"a call in the init of an if", variable, "func g() int { return 1 }\n\nfunc f() {\n\tif x := g(); x > 0 {\n\t\tprintln(|x)\n\t}\n}\n", false},
		{"a constant used later", variable, "func f() {\n\tx := 1\n\tprintln()\n\tprintln(|x)\n}\n", true},

		{"an address used later", variable, "type T struct{ P *int }\n\nfunc f() {\n\tn := 1\n\tv := T{P: &n}\n\tprintln()\n\tprintln(|v.P)\n}\n", true},
		{"one constant written two ways", remove, "func f(|a int) int { return a }\n\nfunc g() { f(0x3); f(3) }\n", true},

		{"a method the workspace does not declare", call, "import \"strings\"\n\nfunc f(b strings.Builder) { b.Le|n() }\n", false},
		{"a type conversion", call, "type n int\n\nfunc f() { _ = |n(1) }\n", false},

		{"a body that returns", call, "func g(n int) int {\n\tif n > 0 {\n\t\treturn n\n\t}\n\n\treturn 0\n}\n\nfunc f() { println(|g(1)) }\n", false},
		{"a body that returns, deferred", call, "func g() {\n\treturn\n}\n\nfunc f() { defer |g() }\n", true},

		{"a type without methods", iface, "type T| struct{}\n", false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			text, within := markedSelection(t, "package a\n\n"+tc.src)
			root := writeFiles(t, map[string]string{"go.mod": "module example.com/a\n\ngo 1.24\n", "a.go": text})
			c := refactorClient(t, root, true)

			got := kinds(refactorActionsAt(t, c, filepath.Join(root, "a.go"), within))
			if slices.Contains(got, tc.kind) != tc.offered {
				t.Errorf("offered %v", got)
			}
		})
	}
}

func TestServe_AFunctionThatIsNoTestMayLoseItsParameter(t *testing.T) {
	text, within := markedSelection(t, "package a\n\nimport \"testing\"\n\nfunc Testhelper(|t *testing.T) {}\n")
	root := writeFiles(t, map[string]string{"go.mod": "module example.com/a\n\ngo 1.24\n", "a_test.go": text})
	c := refactorClient(t, root, true)

	actions := refactorActionsAt(t, c, filepath.Join(root, "a_test.go"), within, "refactor.rewrite.removeParam")
	if len(actions) != 1 {
		t.Fatalf("offered %v", kinds(actions))
	}

	result[codeAction](t, c.ask(t, "codeAction/resolve", actions[0]))
}
