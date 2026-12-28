package lsp

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

// generateClient starts a client that resolves actions and creates files.
func generateClient(t *testing.T, root string) *client {
	t.Helper()

	c := connect(t)

	r := c.ask(t, "initialize", map[string]any{
		"rootUri": uriOf(root),
		"capabilities": map[string]any{
			"textDocument": map[string]any{"codeAction": map[string]any{"resolveSupport": map[string]any{"properties": []string{"edit"}}}},
			"workspace": map[string]any{"workspaceEdit": map[string]any{
				"documentChanges": true, "resourceOperations": []string{"create"},
			}},
		},
	})
	if r.Error != nil {
		t.Fatal(r.Error)
	}

	c.send(t, map[string]any{"method": "initialized", "params": map[string]any{}})

	return c
}

// compiles writes files into a copy of root and fails if a package of a module
// there does not type-check.
func compiles(t *testing.T, files map[string]string) {
	t.Helper()

	root := writeFiles(t, files)

	for name := range files {
		if filepath.Base(name) != "go.mod" {
			continue
		}

		loaded, err := packages.Load(&packages.Config{
			Mode: packages.NeedName | packages.NeedSyntax | packages.NeedTypes | packages.NeedImports,
			Dir:  filepath.Join(root, filepath.Dir(name)), Tests: true,
		}, "./...")
		if err != nil {
			t.Fatal(err)
		}

		for _, p := range loaded {
			for _, e := range p.Errors {
				t.Errorf("%v\n%s", e, strings.Join(slices.Collect(maps.Values(files)), "\n"))
			}
		}
	}
}

// editedFiles returns files with the edit of a, asked for in root, made to them.
func editedFiles(t *testing.T, a codeAction, root string, files map[string]string) map[string]string {
	t.Helper()

	if a.Edit == nil {
		t.Fatalf("%s has no edit", a.Title)
	}

	out := maps.Clone(files)

	for _, d := range a.Edit.DocumentChanges {
		uri := d.TextDocument.URI
		if d.Kind != "" {
			continue
		}

		path, err := pathOf(uri)
		if err != nil {
			t.Fatal(err)
		}

		name, err := filepath.Rel(root, path)
		if err != nil {
			t.Fatal(err)
		}

		out[filepath.ToSlash(name)] = edited(t, utf16Encoding, out[filepath.ToSlash(name)], d.Edits)
	}

	return out
}

type generateCase struct {
	name, kind string
	// marked has the mark.
	marked string
	files  map[string]string
	want   []string
	// broken says that the result still has errors the action is not about.
	broken bool
}

var generateCases = []generateCase{
	{
		name: "stub an assertion's methods, with imports", kind: "quickfix.stubMethods", marked: "a.go",
		files: map[string]string{
			"a.go":   "package a\n\nimport \"example.com/a/b\"\n\n// T is é𝄞.\ntype T struct{}\n\nvar _ b.I = /* é𝄞 */ |(*T)(nil)\n",
			"b/b.go": "package b\n\nimport (\n\t\"context\"\n\t\"io\"\n)\n\ntype I interface {\n\tio.Closer\n\tDo(ctx context.Context, t int) (n int, err error)\n}\n",
		},
		want: []string{"func (t1 *T) Do(ctx context.Context, t int) (n int, err error) {", "func (t1 *T) Close() error {", "\t\"context\"\n"},
	},
	{
		name: "stub for a value argument, beside other methods", kind: "quickfix.stubMethods", marked: "a.go",
		files: map[string]string{
			"a.go": "package a\n\nimport \"fmt\"\n\ntype T int\n\nfunc (x T) Other() {} // kept\n\nfunc f() { fmt.Println(); g(|T(1)) }\n",
			"b.go": "package a\n\ntype I interface{ M(...string) }\n\nfunc g(I) {}\n",
		},
		want: []string{"func (x T) Other() {} // kept\n\nfunc (x T) M(...string) {", "panic(\"unimplemented\")"},
	},
	{
		name: "stub a generic type for a generic interface", kind: "quickfix.stubMethods", marked: "a.go",
		files: map[string]string{
			"a.go": "package a\n\ntype S[E any] struct{ e E }\n\ntype G[V any] interface{ Get() V }\n\nfunc f[E any]() G[E] {\n\treturn |&S[E]{}\n}\n",
		},
		want: []string{"func (s *S[E]) Get() E {"},
	},
	{
		name: "stub in a test file", kind: "quickfix.stubMethods", marked: "a_test.go",
		files: map[string]string{
			"a.go":      "package a\n",
			"a_test.go": "package a\n\nimport \"io\"\n\ntype T struct{}\n\nfunc f() {\n\tvar w io.Writer\n\tw = |T{}\n\t_ = w\n}\n",
		},
		want: []string{"func (t T) Write(p []byte) (n int, err error) {"},
	},
	{
		name: "stub a return in a nested module", kind: "quickfix.stubMethods", marked: "sub/s.go",
		files: map[string]string{
			"a.go":       "package a\n",
			"sub/go.mod": "module example.com/a/sub\n\ngo 1.24\n",
			"sub/s.go":   "package sub\n\ntype T struct{}\n\nfunc f() (int, error) {\n\treturn 0, |&T{}\n}\n",
		},
		want: []string{"func (t *T) Error() string {"},
	},
	{
		name: "declare a function", kind: "quickfix.declare", marked: "a.go",
		files: map[string]string{
			"a.go": "package a\n\nimport \"time\"\n\nfunc f(name string) {\n\tvar n int = |count(name, time.Second, 2)\n\t_ = n\n} // end\n",
		},
		want: []string{"} // end\n\nfunc count(name string, second time.Duration, arg int) int {\n\tpanic(\"unimplemented\")\n}"},
	},
	{
		name: "declare a method", kind: "quickfix.declare", marked: "a.go",
		files: map[string]string{
			"a.go":   "package a\n\nimport \"example.com/a/b\"\n\nfunc f(t *b.T) {\n\tok, err := t.|Check(1)\n\t_, _ = ok, err\n}\n",
			"b/b.go": "package b\n\ntype T struct{}\n",
		},
		want: []string{"func (t *T) Check(arg int) (bool, error) {"},
	},
	{
		name: "declare a field", kind: "quickfix.declare", marked: "a.go",
		files: map[string]string{
			"a.go": "package a\n\ntype T struct{ a int }\n\nfunc f(t T) string {\n\treturn t.|name\n}\n",
		},
		want: []string{"name string\n}"},
	},
	{
		name: "declare a variable", kind: "quickfix.declare", marked: "a.go",
		files: map[string]string{
			"a.go": "package a\n\nfunc f() {\n\tif |ready {\n\t}\n}\n",
		},
		want: []string{"\tvar ready bool\n\tif ready {"},
	},
	{
		name: "declare what is assigned", kind: "quickfix.declare", marked: "a.go",
		files: map[string]string{
			"a.go": "package a\n\nfunc f() {\n\t|x = 1\n\tprintln(x)\n}\n",
		},
		want: []string{"x := 1"},
	},
	{
		name: "declare in an external test", kind: "quickfix.declare", marked: "a_test.go",
		files: map[string]string{
			"a.go":      "package a\n",
			"a_test.go": "package a_test\n\nimport \"testing\"\n\nfunc TestF(t *testing.T) {\n\t|check(t, 1)\n}\n",
		},
		want: []string{"func check(t *testing.T, arg int) {"},
	},
	{
		name: "fill a struct", kind: "refactor.rewrite.fillStruct", marked: "a.go",
		files: map[string]string{
			"a.go":   "package a\n\nimport \"example.com/a/b\"\n\nfunc f(name string) b.T {\n\treturn b.T{|}\n}\n",
			"b/b.go": "package b\n\nimport \"time\"\n\ntype K int\n\ntype T struct {\n\tName string\n\tAt   time.Time\n\tK    K\n\tP    *T\n\tm    int\n}\n",
		},
		want: []string{"Name: name,", "At:   time.Time{},", "K:    0,", "P:    nil,", "\t\"time\"\n"},
	},
	{
		name: "fill the rest of a struct", kind: "refactor.rewrite.fillStruct", marked: "a.go",
		files: map[string]string{
			"a.go": "package a\n\ntype T[V any] struct {\n\tA, B V\n}\n\nfunc f() T[string] {\n\treturn T[string]{A: \"a\" /* é𝄞 */|}\n}\n",
		},
		want: []string{`T[string]{A: "a", B: "" /* é𝄞 */}`},
	},
	{
		name: "fill a switch of constants", kind: "refactor.rewrite.fillSwitch", marked: "a.go",
		files: map[string]string{
			"a.go":   "package a\n\nimport \"example.com/a/b\"\n\nfunc f(c b.C) {\n\tswi|tch c {\n\tcase b.Red:\n\t}\n}\n",
			"b/b.go": "package b\n\ntype C int\n\nconst (\n\tRed C = iota\n\tGreen\n\tBlue\n\tsecret\n\tAlso = Blue\n)\n",
		},
		want: []string{"case b.Red:\n\tcase b.Green:\n\tcase b.Blue:\n\t}"},
	},
	{
		name: "fill a type switch", kind: "refactor.rewrite.fillSwitch", marked: "a.go",
		files: map[string]string{
			"a.go": "package a\n\ntype S interface{ s() }\n\ntype A struct{}\n\nfunc (A) s() {}\n\ntype B struct{}\n\nfunc (*B) s() {}\n\nfunc f(v S) {\n\tswitch v.(type) {|\n\tcase A:\n\t}\n}\n",
		},
		want: []string{"case A:\n\tcase *B:\n\t}"},
	},
	{
		name: "add tags", kind: "refactor.rewrite.addTags", marked: "a.go",
		files: map[string]string{
			"a.go": "package a\n\ntype T| struct {\n\tUserID     int // one\n\tHTTPServer int `yaml:\"s\"`\n\tother      int\n}\n",
		},
		want: []string{"`json:\"user_id\"` // one", "`yaml:\"s\" json:\"http_server\"`", "other      int"},
	},
	{
		name: "remove tags", kind: "refactor.rewrite.removeTags", marked: "a.go",
		files: map[string]string{
			"a.go": "package a\n\ntype T struct {\n\tA int `json:\"a\"`\n\t|B int `json:\"b\"`\n}\n",
		},
		want: []string{"`json:\"a\"`\n\tB int\n"},
	},
	{
		name: "add a test to a file", kind: "source.addTest", marked: "a.go",
		files: map[string]string{
			"a.go":      "package a\n\nimport \"context\"\n\ntype T struct{}\n\nfunc (t *T) |Sum(ctx context.Context, name string, n ...int) ([]int, error) { return n, nil }\n",
			"a_test.go": "package a\n\nimport \"testing\"\n\nfunc TestOther(t *testing.T) {}\n",
		},
		want: []string{"func TestT_Sum(t *testing.T) {", "tt.recv.Sum(t.Context(), tt.name1, tt.n...)", "reflect.DeepEqual(got, tt.want)", "wantErr bool"},
	},
	{
		name: "add a test from outside the package", kind: "source.addTest", marked: "a.go",
		files: map[string]string{
			"a.go":      "package a\n\ntype N int\n\nfunc |Twice(n N) N { return 2 * n }\n",
			"a_test.go": "package a_test\n",
		},
		want: []string{"a.Twice(tt.n)", "n    a.N", "\"example.com/a\""},
	},
	{
		name: "add a test in a new file", kind: "source.addTest", marked: "a.go",
		files: map[string]string{
			"a.go": "package a\n\nfunc |twice(n int) int { return 2 * n }\n",
		},
		want: []string{"package a\n", "func Test_twice(t *testing.T) {", "got := twice(tt.n)"},
	},
	{
		name: "declare a function whose results are all that is returned", kind: "quickfix.declare", marked: "a.go",
		files: map[string]string{
			"a.go": "package a\n\nfunc f() (int, error) {\n\treturn |load(1)\n}\n",
		},
		want: []string{"func load(arg int) (int, error) {"},
	},
	{
		name: "declare a function whose results a var takes", kind: "quickfix.declare", marked: "a.go",
		files: map[string]string{
			"a.go": "package a\n\nfunc f() {\n\tvar n, err = |load()\n\t_, _ = n, err\n}\n",
		},
		want: []string{"func load() (any, any) {"},
	},
	{
		name: "stub for an interface with two type arguments", kind: "quickfix.stubMethods", marked: "a.go",
		files: map[string]string{
			"a.go": "package a\n\ntype M[K comparable, V any] interface{ Get(K) V }\n\ntype S struct{}\n\nvar _ M[string, int] = |&S{}\n",
		},
		want: []string{"func (s *S) Get(string) int {"},
	},
	{
		name: "stub for an interface written as a literal", kind: "quickfix.stubMethods", marked: "a.go",
		files: map[string]string{
			"a.go": "package a\n\ntype S struct{}\n\nvar _ interface{ Get(n int) (string, error) } = |&S{}\n",
		},
		want: []string{"func (s *S) Get(n int) (string, error) {"},
	},
	{
		name: "declare a sum before the loops and the comment above them", kind: "quickfix.declare", marked: "a.go",
		files: map[string]string{
			"a.go": "package a\n\nfunc f(n int) {\n\t// Add them up.\n\t// All of them.\n\tfor range n {\n\t\tfor i := range n {\n\t\t\t|total += i\n\t\t}\n\t}\n}\n",
		},
		want: []string{"\tvar total int\n\t// Add them up.\n\t// All of them.\n\tfor range n {"}, broken: true,
	},
	{
		name: "declare a counter before a labelled loop", kind: "quickfix.declare", marked: "a.go",
		files: map[string]string{
			"a.go": "package a\n\nfunc f(n int) {\nouter:\n\tfor range n {\n\t\t|count++\n\t\tbreak outer\n\t}\n\tprintln(count)\n}\n",
		},
		want: []string{"var count int\nouter:\n\tfor range n {"},
	},
	{
		name: "declare above the comment of the statement", kind: "quickfix.declare", marked: "a.go",
		files: map[string]string{
			"a.go": "package a\n\nfunc f() {\n\t// Say it.\n\tprintln(|word == \"\")\n}\n",
		},
		want: []string{"\tvar word string\n\t// Say it.\n\tprintln("},
	},
	{
		name: "declare a sum that is assigned to itself with var", kind: "quickfix.declare", marked: "a.go",
		files: map[string]string{
			"a.go": "package a\n\nfunc f(n int) {\n\tfor i := range n {\n\t\t|total = i + len([]int{total})\n\t}\n}\n",
		},
		want: []string{"\tvar total int\n\tfor i := range n {"},
	},
	{
		name: "invert an if with an else, its comparisons and and", kind: "refactor.rewrite.invertIf", marked: "a.go",
		files: map[string]string{
			"a.go": "package a\n\nfunc f(n int, s string) int {\n\tif |n < 1 && s != \"\" {\n\t\treturn 1\n\t} else {\n\t\treturn 2\n\t}\n}\n",
		},
		want: []string{"if n >= 1 || s == \"\" {\n\t\treturn 2\n\t} else {\n\t\treturn 1\n\t}"},
	},
	{
		name: "invert keeps < on floats, as NaN is not ordered", kind: "refactor.rewrite.invertIf", marked: "a.go",
		files: map[string]string{
			"a.go": "package a\n\nfunc f(x float64) int {\n\tif |x < 1.5 {\n\t\treturn 1\n\t} else {\n\t\treturn 2\n\t}\n}\n",
		},
		want: []string{"if !(x < 1.5) {\n\t\treturn 2\n\t} else {\n\t\treturn 1\n\t}"},
	},
	{
		name: "invert a comparison of a name that nothing declares", kind: "refactor.rewrite.invertIf", marked: "a.go",
		files: map[string]string{
			"a.go": "package a\n\nfunc f() int {\n\tif |undefinedThing < 2 {\n\t\treturn 1\n\t} else {\n\t\treturn 2\n\t}\n}\n",
		},
		want: []string{"if !(undefinedThing < 2) {"}, broken: true,
	},
	{
		name: "invert a negation, a call and an or", kind: "refactor.rewrite.invertIf", marked: "a.go",
		files: map[string]string{
			"a.go": "package a\n\nfunc ready(n int) bool { return n > 0 }\n\nfunc f(n int, p bool) int {\n\tif |!ready(n) || p && n == 2 {\n\t\treturn 1\n\t} else {\n\t\treturn 2\n\t}\n}\n",
		},
		want: []string{"if ready(n) && (!p || n != 2) {"},
	},
	{
		name: "split the arguments of a call onto lines", kind: "refactor.rewrite.splitLines", marked: "a.go",
		files: map[string]string{
			"a.go": "package a\n\nfunc g(x, y, z int) int { return x }\n\nfunc f(a, b, c int) int {\n\treturn g(|a, b, c)\n}\n",
		},
		want: []string{"return g(\n\t\ta,\n\t\tb,\n\t\tc,\n\t)"},
	},
	{
		name: "split the parameters of a function", kind: "refactor.rewrite.splitLines", marked: "a.go",
		files: map[string]string{
			"a.go": "package a\n\nfunc f(|a int, b string) {}\n",
		},
		want: []string{"func f(\n\ta int,\n\tb string,\n) {"},
	},
	{
		name: "split the elements of a literal", kind: "refactor.rewrite.splitLines", marked: "a.go",
		files: map[string]string{
			"a.go": "package a\n\nvar _ = []int{|1, 2}\n",
		},
		want: []string{"[]int{\n\t1,\n\t2,\n}"},
	},
	{
		name: "join the lines of a call", kind: "refactor.rewrite.joinLines", marked: "a.go",
		files: map[string]string{
			"a.go": "package a\n\nfunc g(x, y int) int { return x }\n\nfunc f(a, b int) int {\n\treturn g(|a,\n\t\tb,\n\t)\n}\n",
		},
		want: []string{"return g(a, b)"},
	},
	{
		name: "split a call in a file with CRLF line ends", kind: "refactor.rewrite.splitLines", marked: "a.go",
		files: map[string]string{
			"a.go": "package a\r\n\r\nfunc g(x, y int) int { return x }\r\n\r\nfunc f(a, b int) int {\r\n\treturn g(|a, b)\r\n}\r\n",
		},
		want: []string{"return g(\r\n\t\ta,\r\n\t\tb,\r\n\t)"},
	},
	{
		name: "join the elements of a literal", kind: "refactor.rewrite.joinLines", marked: "a.go",
		files: map[string]string{
			"a.go": "package a\n\ntype T struct{ A, B int }\n\nvar _ = T{\n\t|A: 1,\n\tB: 2,\n}\n",
		},
		want: []string{"T{A: 1, B: 2}"},
	},
	{
		name: "change a quoted string to a raw one", kind: "refactor.rewrite.changeQuote", marked: "a.go",
		files: map[string]string{
			"a.go": "package a\n\nvar s = |\"hi\"\n",
		},
		want: []string{"var s = `hi`"},
	},
	{
		name: "change a raw string to a quoted one", kind: "refactor.rewrite.changeQuote", marked: "a.go",
		files: map[string]string{
			"a.go": "package a\n\nvar s = |`héllo`\n",
		},
		want: []string{"var s = \"héllo\""},
	},
}

func TestServe_GeneratesCode(t *testing.T) {
	for _, tc := range generateCases {
		t.Run(tc.name, func(t *testing.T) {
			files := maps.Clone(tc.files)
			marked := tc.marked

			// The mark is in the first file that has one.
			for name, src := range files {
				if strings.Contains(src, "|") && name != marked && !strings.Contains(files[marked], "|") {
					marked = name
				}
			}

			text, within := markedSelection(t, files[marked])
			files[marked] = text
			files["go.mod"] = "module example.com/a\n\ngo 1.24\n"

			root := writeFiles(t, files)
			c := generateClient(t, root)

			actions := refactorActionsAt(t, c, filepath.Join(root, marked), within)

			i := slices.IndexFunc(actions, func(a codeAction) bool { return a.Kind == tc.kind })
			if i < 0 {
				t.Fatalf("offered %v", titles(actions))
			}

			if strings.HasPrefix(tc.kind, quickFix) && len(actions[i].Diagnostics) != 1 {
				t.Errorf("diagnostics %v", actions[i].Diagnostics)
			}

			resolved := result[codeAction](t, c.ask(t, "codeAction/resolve", actions[i]))
			changed := editedFiles(t, resolved, root, files)

			if strings.Contains(tc.name, "new file") {
				kind := resolved.Edit.DocumentChanges[0].Kind
				if kind != "create" {
					t.Errorf("first change is %q", kind)
				}
			}

			all := strings.Join(slices.Collect(maps.Values(changed)), "\n")
			for _, want := range tc.want {
				if !strings.Contains(all, want) {
					t.Errorf("no %q in\n%s", want, all)
				}
			}

			if !tc.broken {
				compiles(t, changed)
			}
		})
	}
}

func titles(actions []codeAction) []string {
	var out []string
	for _, a := range actions {
		out = append(out, a.Kind+": "+a.Title)
	}

	return out
}

func TestServe_GeneratingActionsAreOfferedOnlyWhereTheyApply(t *testing.T) {
	const (
		fill   = "refactor.rewrite.fillStruct"
		cases  = "refactor.rewrite.fillSwitch"
		add    = "refactor.rewrite.addTags"
		remove = "refactor.rewrite.removeTags"
		test   = "source.addTest"
		stub   = "quickfix.stubMethods"
		decl   = "quickfix.declare"
		invert = "refactor.rewrite.invertIf"
		split  = "refactor.rewrite.splitLines"
		join   = "refactor.rewrite.joinLines"
		quote  = "refactor.rewrite.changeQuote"
	)

	table := []struct {
		name, kind, src string
		offered         bool
	}{
		{"a full struct", fill, "type T struct{ a int }\n\nvar _ = T{a: 1|}\n", false},
		{"a slice", fill, "var _ = []int{|}\n", false},
		{"values without names", fill, "type T struct{ a, b int }\n\nvar _ = T{1, |2}\n", false},
		{"a full struct of another package", fill, "import \"go/token\"\n\nvar _ = token.Position{Filename: \"\", Offset: 0, Line: 0, Column: 0|}\n", false},
		{"every constant", cases, "type c int\n\nconst one c = 1\n\nfunc f(v c) {\n\tswi|tch v {\n\tcase one:\n\t}\n}\n", false},
		{"types of a sealed interface of another package", cases, "import \"go/ast\"\n\nfunc f(e ast.Expr) {\n\tswi|tch e.(type) {\n\t}\n}\n", false},
		{"a switch with a default", cases, "type c int\n\nconst one c = 1\n\nfunc f(v c) {\n\tswi|tch v {\n\tdefault: // other\n\t}\n}\n", false},
		{"cases written out", cases, "func f(s string) {\n\tswi|tch s {\n\tcase \"a\":\n\t}\n}\n", false},
		{"inside a case", cases, "func f(s any) {\n\tswitch s.(type) {\n\tcase int:\n\t\tprint|ln()\n\t}\n}\n", false},
		{"every field tagged", add, "type T| struct {\n\tA int `json:\"a\"`\n}\n", false},
		{"no tags", remove, "type T| struct{ A int }\n", false},
		{"main", test, "func ma|in() {}\n", false},
		{"a generic function", test, "func F|[E any](E) {}\n", false},
		{"code that compiles", stub, "type T struct{}\n\nvar _ = |T{}\n", false},
		{"another method's signature", stub, "type T struct{}\n\nfunc (T) M() {}\n\ntype I interface{ M(int) }\n\nvar _ I = |T{}\n", false},
		{"an if with an else", invert, "func f(n int) int {\n\tif |n > 1 {\n\t\treturn 1\n\t} else {\n\t\treturn 2\n\t}\n\treturn 0\n}\n", true},
		{"an if without an else", invert, "func f(n int) int {\n\tif |n > 1 {\n\t\treturn 1\n\t}\n\treturn 0\n}\n", false},
		{"an else if", invert, "func f(n int) int {\n\tif |n > 1 {\n\t\treturn 1\n\t} else if n < 0 {\n\t\treturn 2\n\t}\n\treturn 0\n}\n", false},
		{"a comment in the condition", invert, "func f(n int) int {\n\tif n > /* c */ |1 {\n\t\treturn 1\n\t} else {\n\t\treturn 2\n\t}\n}\n", false},
		{"a call on one line", split, "func g(x, y int) {}\n\nfunc f(a, b int) {\n\tg(|a, b)\n}\n", true},
		{"one argument", split, "func g(x int) {}\n\nfunc f(a int) {\n\tg(|a)\n}\n", false},
		{"a call over lines to split", split, "func g(x, y int) {}\n\nfunc f(a, b int) {\n\tg(|a,\n\t\tb)\n}\n", false},
		{"a call with a comment", split, "func g(x, y int) {}\n\nfunc f(a, b int) {\n\tg(|a, /* c */ b)\n}\n", false},
		{"a call with dots", split, "func g(x ...int) {}\n\nfunc f(a int, b []int) {\n\tg(|a, b...)\n}\n", false},
		{"a call over lines", join, "func g(x, y int) {}\n\nfunc f(a, b int) {\n\tg(|a,\n\t\tb,\n\t)\n}\n", true},
		{"a call on one line to join", join, "func g(x, y int) {}\n\nfunc f(a, b int) {\n\tg(|a, b)\n}\n", false},
		{"a call over lines with a comment", join, "func g(x, y int) {}\n\nfunc f(a, b int) {\n\tg(|a,\n\t\t// c\n\t\tb,\n\t)\n}\n", false},
		{"a call over lines with dots", join, "func g(x ...int) {}\n\nfunc f(a int, b []int) {\n\tg(|a,\n\t\tb...)\n}\n", false},
		{"a quoted string", quote, "var _ = |\"x\"\n", true},
		{"a string with a backquote", quote, "var _ = |\"a`b\"\n", false},
		{"a string with a carriage return", quote, "var _ = |\"a\\rb\"\n", false},
		{"a string with an escape character", quote, "var _ = |\"\\x1b[31m\"\n", false},
		{"a string that reorders the text", quote, "var _ = |\"\\u202e\"\n", false},
		{"a string with a space of no width", quote, "var _ = |\"a\\u200bb\"\n", false},
		{"a string of lines", quote, "var _ = |\"a\\n\\tb\"\n", true},
		{"a string that is not UTF-8", quote, "var _ = |\"\\xff\"\n", false},
		{"an import", quote, "import |\"fmt\"\n\nvar _ fmt.Stringer\n", false},
		{"an undefined type", decl, "var _ |Missing\n", false},
		{"a package that is not imported", decl, "var _ = |fmt.Sprint()\n", false},
		{"a name that is only selected from", decl, "var _ = |thing.Field\n", false},
		{"a method of int", decl, "func f(n int) { n.|Close() }\n", false},
		{"a method of an interface", decl, "type I interface{}\n\nfunc f(i I) { i.|Close() }\n", false},
		{"a method of a type outside the workspace", decl, "import \"strings\"\n\nfunc f(b strings.Builder) { b.|Close() }\n", false},
		{"a field of a type that is no struct", decl, "type N int\n\nfunc f(n N) int { return n.|size }\n", false},
		{"a method of a type that is no struct", decl, "type N int\n\nfunc f(n N) { n.|Close() }\n", true},
	}

	for _, tc := range table {
		t.Run(tc.name, func(t *testing.T) {
			text, within := markedSelection(t, "package a\n\n"+tc.src)
			root := writeFiles(t, map[string]string{"go.mod": "module example.com/a\n\ngo 1.24\n", "a.go": text})
			c := generateClient(t, root)

			actions := refactorActionsAt(t, c, filepath.Join(root, "a.go"), within)
			if slices.ContainsFunc(actions, func(a codeAction) bool { return a.Kind == tc.kind }) != tc.offered {
				t.Errorf("offered %v", titles(actions))
			}
		})
	}

	t.Run("a new test file the client cannot create", func(t *testing.T) {
		text, within := markedSelection(t, "package a\n\nfunc F|() {}\n")
		root := writeFiles(t, map[string]string{"go.mod": "module example.com/a\n\ngo 1.24\n", "a.go": text})
		c := refactorClient(t, root, true)

		got := refactorActionsAt(t, c, filepath.Join(root, "a.go"), within)
		if slices.ContainsFunc(got, func(a codeAction) bool { return a.Kind == test }) {
			t.Errorf("offered %v", titles(got))
		}

		_, err := os.Stat(filepath.Join(root, "a_test.go"))
		if err == nil {
			t.Error("a file was written")
		}
	})
}

// Unsaved text is what code is generated from, and a file that does not parse
// does not stop it.
func TestServe_GeneratesFromUnsavedText(t *testing.T) {
	files := map[string]string{
		"go.mod": "module example.com/a\n\ngo 1.24\n",
		"a.go":   "package a\n",
		"b.go":   "package a\n",
		"c/c.go": "package c\n\nfunc f( {\n",
	}
	root := writeFiles(t, files)
	c := generateClient(t, root)
	text, within := markedSelection(t, "package a\r\n\r\ntype T struct{}\r\n\r\nvar _ I = |T{}\r\n")
	texts := map[string]string{"a.go": text, "b.go": "package a\n\ntype I interface{ Unsaved() }\n"}

	for name, text := range texts {
		c.send(t, map[string]any{"method": "textDocument/didOpen", "params": map[string]any{
			"textDocument": map[string]any{"uri": uriOf(filepath.Join(root, name)), "languageId": "go", "version": 3, "text": text},
		}})
	}

	actions := refactorActionsAt(t, c, filepath.Join(root, "a.go"), within, quickFix)
	if len(actions) != 1 {
		t.Fatalf("offered %v", titles(actions))
	}

	resolved := result[codeAction](t, c.ask(t, "codeAction/resolve", actions[0]))
	got := editedFiles(t, resolved, root, texts)["a.go"]

	if !strings.Contains(got, "func (t T) Unsaved() {\r\n") || strings.Count(got, "\n") != strings.Count(got, "\r\n") {
		t.Errorf("got %q", got)
	}
}

func TestServe_RepairsReachAClientThatCannotResolve(t *testing.T) {
	text, within := markedSelection(t, "package a\n\nfunc f() {\n\t|g()\n}\n")
	root := writeFiles(t, map[string]string{"go.mod": "module example.com/a\n\ngo 1.24\n", "a.go": text})
	c := refactorClient(t, root, false)

	actions := refactorActionsAt(t, c, filepath.Join(root, "a.go"), within)
	if len(actions) != 1 || actions[0].Kind != "quickfix.declare" {
		t.Fatalf("offered %v", titles(actions))
	}

	got := editedFiles(t, actions[0], root, map[string]string{"a.go": text})["a.go"]
	if !strings.Contains(got, "func g() {") {
		t.Errorf("got %q", got)
	}
}

func TestServe_ImportsThePackageOfAnUndefinedName(t *testing.T) {
	text, within := markedSelection(t, "package a\n\nimport \"os\"\n\nvar _ = os.Args\n\nfunc f() { |fmt.Println() }\n")
	files := map[string]string{"go.mod": "module example.com/a\n\ngo 1.24\n", "a.go": text}
	root := writeFiles(t, files)
	c := generateClient(t, root)

	actions := result[[]codeAction](t, c.ask(t, "textDocument/codeAction", map[string]any{
		"textDocument": map[string]any{"uri": uriOf(filepath.Join(root, "a.go"))}, "range": within,
		"context": map[string]any{"diagnostics": []any{}, "only": []string{"quickfix"}},
	}))
	if got := titles(actions); !slices.Equal(got, []string{`quickfix: Import "fmt"`}) {
		t.Fatalf("offered %v", got)
	}

	compiles(t, editedFiles(t, actions[0], root, files))
}

func TestServe_AddingTagsNeverGivesTwoFieldsOneName(t *testing.T) {
	for _, tc := range []struct{ name, fields, reason string }{
		{"two names in snake case", "ID, _ int\n\tId int", "share a tag"},
		{"two fields", "ID int\n\tId int", `ID and Id would both be "id" in json`},
		{"a tag that has the name", "Name string\n\tOther string `json:\"name\"`", `both be "name"`},
		{"two names on a line", "A int\n\tName, Other string", "Name and Other share a tag"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text, within := markedSelection(t, "package a\n\ntype |T struct {\n\t"+tc.fields+"\n}\n")
			root := writeFiles(t, map[string]string{"go.mod": "module example.com/a\n\ngo 1.24\n", "a.go": text})
			c := generateClient(t, root)

			actions := refactorActionsAt(t, c, filepath.Join(root, "a.go"), within, "refactor.rewrite.addTags")
			if len(actions) != 1 {
				t.Fatalf("offered %v", titles(actions))
			}

			r := c.ask(t, "codeAction/resolve", actions[0])
			if r.Error == nil || !strings.Contains(r.Error.Message, tc.reason) {
				t.Errorf("resolve = %+v %s", r.Error, r.Result)
			}
		})
	}
}

func TestServe_FillingLeavesOutFieldsNewerThanTheModule(t *testing.T) {
	text, within := markedSelection(t, "package a\n\nimport \"net/http\"\n\nvar _ = http.Server{|}\n")
	files := map[string]string{"go.mod": "module example.com/a\n\ngo 1.23\n", "a.go": text}
	root := writeFiles(t, files)
	c := generateClient(t, root)

	actions := refactorActionsAt(t, c, filepath.Join(root, "a.go"), within, "refactor.rewrite.fillStruct")
	if len(actions) != 1 {
		t.Fatalf("offered %v", titles(actions))
	}

	got := editedFiles(t, result[codeAction](t, c.ask(t, "codeAction/resolve", actions[0])), root, files)["a.go"]
	if !strings.Contains(got, "Addr:") || strings.Contains(got, "HTTP2:") || strings.Contains(got, "Protocols:") {
		t.Errorf("filled:\n%s", got)
	}
}

func TestServe_StubbingATypeOfAnotherModuleSaysSo(t *testing.T) {
	text, within := markedSelection(t, "package a\n\nimport \"example.com/b\"\n\ntype I interface{ M() }\n\nvar _ I = |&b.T{}\n")
	root := writeFiles(t, map[string]string{
		"go.work": "go 1.24\n\nuse (\n\t./a\n\t./b\n)\n",
		"a/go.mod": "module example.com/a\n\ngo 1.24\n", "a/a.go": text,
		"b/go.mod": "module example.com/b\n\ngo 1.24\n", "b/b.go": "package b\n\ntype T struct{}\n",
	})
	c := generateClient(t, root)

	actions := refactorActionsAt(t, c, filepath.Join(root, "a", "a.go"), within, "quickfix.stubMethods")
	if len(actions) != 1 {
		t.Fatalf("offered %v", titles(actions))
	}

	r := c.ask(t, "codeAction/resolve", actions[0])
	if r.Error == nil || !strings.Contains(r.Error.Message, "another module") {
		t.Errorf("resolve = %+v %s", r.Error, r.Result)
	}
}
