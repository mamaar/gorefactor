package lsp

import (
	"os/exec"
	"strings"
	"testing"
)

// say prints when it runs, so that the output shows the order of initialization.
const say = "\nfunc say(s string) string { println(\">\", s); return s }\n"

// printed runs go with args in a copy of files and returns the lines that its
// println calls marked.
func printed(t *testing.T, files map[string]string, args []string) string {
	t.Helper()

	cmd := exec.Command("go", args...)
	cmd.Dir = writeFiles(t, files)

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go %v: %v\n%s", args, err, out)
	}

	var marked []string

	for line := range strings.SplitSeq(string(out), "\n") {
		if strings.HasPrefix(line, ">") {
			marked = append(marked, line)
		}
	}

	return strings.Join(marked, "\n")
}

func program(decls string) map[string]string {
	return map[string]string{"main.go": "package main\n\n" + decls}
}

func TestServe_AMoveThatKeepsTheOrderOfInitializationIsMade(t *testing.T) {
	run := []string{"run", "."}

	cases := []struct {
		name  string
		files map[string]string
		args  []string
	}{
		{"an error beside a table of it and a variable from the environment", program("import (\n\t\"errors\"\n\t\"os\"\n)\n\nvar |ErrX = errors.New(\"x\")\n\nvar codes = map[error]int{ErrX: 404}\n\nvar home = os.Getenv(\"HOME\")\n\nfunc main() { println(\">\", codes[ErrX], home) }\n"), run},
		{"an error that a function of the only running initializer uses", program("import \"errors\"\n\nvar |ErrX = errors.New(\"x\")\n\nvar tab = build()\n\nfunc build() []error { println(\">\", ErrX.Error()); return []error{ErrX} }\n\nfunc main() { println(\">\", len(tab)) }\n"), run},
		{"a mutex that the initializer of another variable locks", program("import \"sync\"\n\nvar |mu sync.Mutex\n\nvar reg = build()\n\nfunc build() int { mu.Lock(); defer mu.Unlock(); println(\">\"); return 1 }\n\nfunc main() { println(\">\", reg) }\n"), run},
		{"a list of errors when nothing runs", program("import \"errors\"\n\nvar ErrA = errors.New(\"a\")\n\nvar ErrB = errors.New(\"b\")\n\nvar |All = []error{ErrA, ErrB}\n\nfunc main() { println(\">\", len(All)) }\n"), run},
		{"another package's variable when nothing runs", program("import \"net/http\"\n\nvar |C = http.DefaultClient\n\nfunc main() { println(\">\", C != nil) }\n"), run},
		{"the only initializer that runs", program("var |x = say(\"x\")\n\nfunc main() { println(\">\", x) }\n" + say), run},
		{"the last of several initializers that run", program("var a = say(\"a\")\n\nvar b = say(\"b\")\n\n«var z = say(\"z\")\n\nvar c = say(\"c\")»\n\nfunc main() { println(\">\", a, b, z, c) }\n" + say), run},
		{"an initializer that another one waits for", program("var a = say(\"a\")\n\nvar |b = say(a + \"b\")\n\nvar c = say(b + \"c\")\n\nfunc main() {}\n" + say), run},
		{"a value between two that run", program("import \"errors\"\n\nvar a = say(\"a\")\n\nvar |word = errors.New(\"w\")\n\nvar b = say(word.Error())\n\nfunc main() { println(\">\", a, b) }\n" + say), run},
		{"harmless calls between two that run", program("import (\n\t\"errors\"\n\t\"fmt\"\n\t\"math/big\"\n\t\"reflect\"\n\t\"strings\"\n\t\"sync\"\n\t\"text/template\"\n)\n\nvar a = say(\"a\")\n\n«var (\n\tzerr = fmt.Errorf(\"e %d\", 1)\n\ttext = fmt.Sprintf(\"%d\", 2) + fmt.Sprint(3)\n\tn = big.NewInt(4)\n\tline = strings.Repeat(\"-\", 5)\n\twords = strings.NewReplacer(\"a\", \"b\")\n\tpage = template.Must(template.New(\"a\").Parse(\"b\"))\n\tonce = sync.OnceFunc(func() {})\n\tvalue = sync.OnceValue(func() int { return 1 })\n\tpair = sync.OnceValues(func() (int, int) { return 1, 2 })\n\tkind = reflect.TypeFor[error]()\n\tgone = errors.New(\"gone\")\n)»\n\nvar b = say(\"b\")\n\nfunc main() { _, _, _, _, _ = zerr, n, words, once, pair; println(\">\", a, b, text, line, page.Name(), value(), kind.String(), gone.Error()) }\n" + say), run},
		{
			"a date that changes places with another harmless call",
			map[string]string{
				"a.go":    "package main\n\nimport (\n\t\"math/big\"\n\t\"time\"\n)\n\nvar |day = time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)\n\nvar n = big.NewInt(1)\n",
				"main.go": "package main\n\nfunc main() { println(\">\", day.Year(), n.Sign()) }\n",
			},
			run,
		},
		{"a variable read by what a method is called through, which nothing runs", program("import \"errors\"\n\nvar |word = errors.New(\"w\")\n\ntype r struct{}\n\nfunc (r) Error() string { return word.Error() }\n\nfunc main() { println(\">\", r{}.Error()) }\n"), run},
		{
			"under a build tag, without a change of places",
			map[string]string{
				"main.go": "package main\n\nvar zz = \"k\"\n\nvar |last = say(\"last\")\n\nfunc main() {}\n" + say,
				"w.go":    "//go:build foo\n\npackage main\n\nvar t1 = len(zz)\n",
			},
			[]string{"run", "-tags", "foo", "."},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, actions, root, texts := offeredAt(t, toNewFileKind, tc.files, "create", "delete")
			if len(actions) != 1 {
				t.Fatalf("offered %v", titles(actions))
			}

			a := result[codeAction](t, c.ask(t, "codeAction/resolve", actions[0]))
			changed, _ := operated(t, a.Edit, root, texts)

			before, after := printed(t, texts, tc.args), printed(t, changed, tc.args)
			if before == "" || before != after {
				t.Errorf("printed %q, and after the move %q", before, after)
			}
		})
	}
}

func TestServe_AMoveThatChangesTheOrderOfInitializationIsRefused(t *testing.T) {
	const env = "var env = map[string]string{}\n\nvar loaded = load()\n\n"

	const load = "\nfunc load() bool { env[\"HOME\"] = \"/\"; return true }\n\nfunc main() {}\n"

	cases := []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"one that runs, moved after another", program("var |x = say(\"x\")\n\nvar y = say(\"y\")\n\nfunc main() {}\n" + say), `say("x") may do something when x is initialized at main.go:3`},
		{"a read of what another writes, moved before it", program(env + "var |Home = env[\"HOME\"]\n" + load), `Home is initialized at main.go:7 from env["HOME"]`},
		{"a read of a counter, moved before what counts", program("var counter int\n\nvar x = next()\n\nvar |B = counter\n\nfunc next() int { counter++; return counter }\n\nfunc main() {}\n"), "B is initialized at main.go:7 from counter"},
		{"a harmless call of what changes", program("import \"strings\"\n\nvar n = 1\n\nvar |s = strings.Repeat(\"a\", n)\n\nvar x = grow()\n\nfunc grow() int { n++; return n }\n\nfunc main() {}\n"), "s is initialized at main.go:7 from strings.Repeat"},
		{"a method that changes a template another has", program("import \"text/template\"\n\nvar |page = template.Must(base.Parse(\"b\"))\n\nvar base = template.New(\"a\")\n\nvar y = say(\"y\")\n\nfunc main() {}\n" + say), `base.Parse("b") may do something`},
		{"a format of what has methods", program("import \"fmt\"\n\nvar |s = fmt.Sprint(v{})\n\nvar y = say(\"y\")\n\ntype v struct{}\n\nfunc main() {}\n" + say), "fmt.Sprint(v{}) may do something"},
		{"a variable without a value, which an initializer waits for", program("var |mu int\n\nvar x = use(&mu)\n\nvar y = say(\"y\")\n\nfunc use(*int) string { return say(\"x\") }\n\nfunc main() {}\n" + say), "y at main.go:7 would be initialized before x at main.go:5"},
		{"a value that an interface method reads", program("import \"errors\"\n\nvar |word = errors.New(\"w\")\n\nvar a = peek()\n\ntype i interface{ read() }\n\ntype r struct{}\n\nfunc (r) read() { println(\">\", word == nil) }\n\nfunc peek() int { i(r{}).read(); return 0 }\n\nfunc main() {}\n"), "word at main.go:5"},
		{"a value that another package reads by calling back", program("import (\n\t\"errors\"\n\t\"fmt\"\n)\n\nvar |word = errors.New(\"w\")\n\nvar a, b = fmt.Println(\">\", r{})\n\ntype r struct{}\n\nfunc (r) String() string { return fmt.Sprint(word) }\n\nfunc main() {}\n"), "word at main.go:8"},
		{
			"the variables of a test file, when the source is one",
			map[string]string{
				"a.go":      "package a\n",
				"a_test.go": "package a\n\nimport \"testing\"\n\nvar |zz = \"k\"\n\nvar order []string\n\nvar t1 = add(zz)\n\nvar t2 = add(\"two\")\n\nfunc add(s string) int { order = append(order, s); return 1 }\n\nfunc TestO(t *testing.T) {}\n",
			},
			"t2 at a_test.go:11 would be initialized before t1",
		},
		{
			"the variables of a file that only a build tag has",
			map[string]string{
				"main.go": "package main\n\nvar |zz = \"k\"\n\nfunc main() {}\n" + say,
				"w.go":    "//go:build foo\n\npackage main\n\nvar t1 = say(zz)\n\nvar t2 = say(\"two\")\n",
			},
			"t2 at w.go:7 would be initialized before t1",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, actions, _, _ := offeredAt(t, toNewFileKind, tc.files, "create", "delete")
			if len(actions) != 1 {
				t.Fatalf("offered %v", titles(actions))
			}

			r := c.ask(t, "codeAction/resolve", actions[0])
			if r.Error == nil || !strings.Contains(r.Error.Message, tc.want) {
				t.Errorf("got %s %v, want a refusal with %q", r.Result, r.Error, tc.want)
			}
		})
	}
}

// imported is a package a, printed by main, and an empty package b.
func imported(decls string) map[string]string {
	return map[string]string{
		"a/a.go":  "package a\n\n" + decls + say,
		"b/b.go":  "package b\n",
		"main.go": "package main\n\nimport _ \"example.com/a/a\"\n\nfunc main() {}\n",
	}
}

func TestServe_AMoveToAnotherPackageKeepsTheOrderOfInitialization(t *testing.T) {
	for name, src := range map[string]string{
		"a value that the only running initializer reads": "var x = say(N)\n\nvar |N = \"n\"\n",
		"a value between two that run":                    "var x = say(\"x\")\n\nvar |N = \"n\"\n\nvar y = say(N)\n",
		"an error beside one that runs":                   "import \"errors\"\n\nvar |ErrX = errors.New(\"x\")\n\nvar x = say(\"x\")\n",
	} {
		t.Run(name, func(t *testing.T) {
			p := prompted(t, imported(src))
			answer := formAnswer{ID: "package", Value: "example.com/a/b"}

			edit, r := p.execute(t, p.offered(t, moveKind), true, answer)
			if r.Error != nil {
				t.Fatal(r.Error)
			}

			changed, _ := operated(t, edit, p.root, p.texts)

			before, after := printed(t, p.texts, []string{"run", "."}), printed(t, changed, []string{"run", "."})
			if before == "" || before != after {
				t.Errorf("printed %q, and after the move %q", before, after)
			}
		})
	}

	for name, tc := range map[string]struct{ src, why string }{
		"reads what init writes": {
			"import \"fmt\"\n\nvar |V = fmt.Sprint(N)\n\nvar N = 1\n\nfunc init() { N = 2 }\n",
			"fmt.Sprint(N) may do something when V is initialized at a.go:5",
		},
		"reads another package's variable": {
			"import \"os\"\n\nvar |V = os.Args\n",
			"V is initialized at a.go:5 from os.Args",
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := prompted(t, imported(tc.src))
			contains(t, "reason", moveRefusal(t, p, "example.com/a/b"), tc.why)
		})
	}
}
