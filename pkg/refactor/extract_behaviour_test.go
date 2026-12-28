package refactor

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mamaar/gorefactor/pkg/types"
)

// An extraction either is refused or leaves the program printing what it did,
// with its comments.
func TestExtractFunctionKeepsBehaviourAndComments(t *testing.T) {
	cases := []struct{ name, src string }{
		{"trailing comment on the last line", `func main() {
	a := 1
	a++ // start end keep:counted
	println(a)
}`},
		{"comment before the first statement on its line", `func main() {
	a := 1
	/* keep:before */ println(a) // start end
}`},
		{"a block on one line", `func main() {
	a := 1
	if a > 1 { println("never") } // start end
}`},
		{"a case on one line", `func main() {
	switch a := 1; a {
	case 2: println("never") // start end
	}
}`},
		{"recover in a deferred function", `func main() {
	defer func() {
		r := recover() // start
		println(r != nil) // end
	}()
	panic("x")
}`},
		{"a closure declared inside", `func main() {
	n := 1
	get := func() int { return n } // start end
	n = 2
	println(get())
}`},
		{"a closure declared before changes a value read inside", `func main() {
	n := 1
	inc := func() { n++ }
	inc() // start
	println(n) // end
}`},
		{"address taken before", `func main() {
	n := 1
	p := &n
	*p = 2 // start
	println(n) // end
}`},
		{"a closure declared inside writes", `func main() {
	n := 1
	set := func() { n = 5 } // start end
	set()
	println(n)
}`},
		{"a deferred closure reads what is assigned inside", `func main() {
	n := 1
	defer func() { println(n) }()
	n = 2 // start end
}`},
		{"a goroutine writes later", `func main() {
	done := make(chan bool)
	n := 0
	go func() { n = 1; done <- true }() // start end
	<-done
	println(n)
}`},
		{"a named result and a deferred closure", `func f() (n int) {
	defer func() { println(n) }()
	n = 2 // start
	println("x") // end
	return n
}

func main() { f() }`},
		{"a range variable", `func main() {
	sum := 0
	for i := range 3 {
		sum += i // start end
	}
	println(sum)
}`},
		{"an array written by index", `func main() {
	var a [3]int
	a[0] = 1 // start end
	println(a[0])
}`},
		{"a struct field through a method value", `type c struct{ n int }

func (x *c) inc() { x.n++ }

func main() {
	var v c
	f := v.inc // start end
	f()
	println(v.n)
}`},
		{"a slice of a local array", `func main() {
	var a [3]int
	s := a[:] // start end
	s[0] = 1
	println(a[0])
}`},
		{"a pointer that a closure holds", `type c struct{ n int }

func main() {
	p := &c{}
	show := func() { println(p.n) }
	p = &c{n: 1} // start
	p.n++
	show() // end
}`},
		{"carriage returns", "func main() {\r\n\ta := 1\r\n\tprintln(a) // start end\r\n}"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := "package main\n\n" + tc.src + "\n"
			eng, ws := writeExtractWorkspace(t, map[string]string{"main.go": src, "go.mod": "module example.com/x\n\ngo 1.25\n"})
			main := filepath.Join(ws.RootPath, "main.go")
			before := goRun(t, ws.RootPath)

			start, end := markedLines(src)

			plan, err := eng.ExtractFunction(ws, types.ExtractFunctionRequest{
				SourceFile: main, StartLine: start, EndLine: end, NewFunctionName: "extracted",
			})
			if err != nil {
				t.Log("refused:", err)
				return
			}

			after, err := NewSerializer().ApplyChangesToContent([]byte(src), plan.Changes)
			if err != nil {
				t.Fatal(err)
			}

			err = os.WriteFile(main, after, 0o644)
			if err != nil {
				t.Fatal(err)
			}

			got := goRun(t, ws.RootPath)
			if got != before {
				t.Errorf("prints %q, printed %q\n%s", got, before, after)
			}

			_, kept, marked := strings.Cut(src, "keep:")
			if marked && !strings.Contains(string(after), "keep:"+kept[:4]) {
				t.Errorf("a comment is lost:\n%s", after)
			}

			if strings.Contains(src, "\r\n") && strings.Count(string(after), "\n") != strings.Count(string(after), "\r\n") {
				t.Logf("mixed line ends: %q", after)
			}
		})
	}
}

func markedLines(src string) (start, end int) {
	for i, line := range strings.Split(src, "\n") {
		if strings.Contains(line, "// start") {
			start = i + 1
		}

		if strings.Contains(line, "// end") || strings.Contains(line, "// start end") {
			end = i + 1
		}
	}

	return start, end
}

// goRun returns what the program in dir prints, and the panic that ends it.
func goRun(t *testing.T, dir string) string {
	t.Helper()

	cmd := exec.Command("go", "run", ".")
	cmd.Dir = dir

	out, _ := cmd.CombinedOutput()
	printed, _, _ := strings.Cut(string(out), "\ngoroutine ")

	return printed
}
