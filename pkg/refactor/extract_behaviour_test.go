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
		{"a function literal writes around itself", `func main() {
	n := 0
	add := func() {
		n = n + 1 // start end
	}
	add()
	add()
	println(n)
}`},
		{"a deferred literal writes a named result", `import "errors"

func closeIt() error { return errors.New("close failed") }

func f() (err error) {
	defer func() {
		cerr := closeIt() // start
		if err == nil {
			err = cerr
		} // end
	}()
	return nil
}

func main() { println(f() != nil) }`},
		{"a literal given to sync.Once writes", `import "sync"

func main() {
	var once sync.Once
	var v int
	once.Do(func() {
		v = 7 // start end
	})
	println(v)
}`},
		{"a literal in a method adds to a total", `type t struct{ n int }

func each(items []int, f func(int)) {
	for _, i := range items {
		f(i)
	}
}

func (v t) sum() int {
	total := 0
	each([]int{1, 2}, func(i int) {
		x := i * v.n // start
		total += x   // end
	})
	return total
}

func main() { println(t{n: 3}.sum()) }`},
		{"a literal empties a buffer declared in a loop", `func main() {
	for range 2 {
		var batch []byte
		emit := func() {
			if len(batch) > 0 { // start
				println(string(batch))
			}
			batch = batch[:0] // end
		}
		batch = append(batch, 'a')
		emit()
		batch = append(batch, 'b')
		emit()
	}
}`},
		{"a literal that calls itself", `func main() {
	count := 0
	var visit func()
	visit = func() {
		count++ // start
		if count < 3 {
			visit()
		} // end
	}
	visit()
	println(count)
}`},
		{"a loop inside a literal", `func main() {
	func() {
		n := 0
		for range 3 {
			println(n)
			n = n + 1 // start end
		}
	}()
}`},
		{"flag.Parse after StringVar", `import (
	"flag"
	"os"
)

func main() {
	os.Args = []string{"x", "-name", "x"}
	var name string
	flag.StringVar(&name, "name", "", "")
	flag.Parse() // start
	if name == "" {
		println("name is required")
		os.Exit(0)
	} // end
	println(name)
}`},
		{"a flag bound to a field", `import "flag"

type options struct{ addr string }

func main() {
	var o options
	fs := flag.NewFlagSet("x", flag.ExitOnError)
	fs.StringVar(&o.addr, "addr", ":80", "") // start end
	fs.Parse([]string{"-addr", ":90"})
	println(o.addr)
}`},
		{"a goroutine given an address", `import (
	"sync"
	"time"
)

func work(wg *sync.WaitGroup, a *int) {
	go func() {
		time.Sleep(50 * time.Millisecond)
		*a = 3
		wg.Done()
	}()
}

func main() {
	var wg sync.WaitGroup
	a := 0
	wg.Add(1)
	work(&wg, &a) // start end
	wg.Wait()
	println(a)
}`},
		{"an address appended", `func main() {
	var ps []*int
	x := 1
	ps = append(ps, &x) // start end
	x = 2
	println(*ps[0])
}`},
		{"an address bound", `func bind(p *int) func() int { return func() int { return *p } }

func main() {
	x := 1
	get := bind(&x) // start end
	x = 2
	println(get())
}`},
		{"a pointer method that returns its receiver", `type t struct{ n int }

func (v *t) self() *t { return v }

func main() {
	var v t
	p := v.self() // start end
	v.n = 2
	println(p.n)
}`},
		{"an address taken in the block and kept", `func bind(p *int) func() int { return func() int { return *p } }

func main() {
	x := 1 // start
	get := bind(&x) // end
	x = 2
	println(get())
}`},
		{"a panic after a named result is set", `func f() (n int) {
	defer func() { recover() }()
	n = 5 // start
	var xs []int
	_ = xs[n] // end
	return n
}

func main() { println(f()) }`},
		{"a panic after a variable a deferred function reads is set", `func main() {
	n := 0
	defer func() {
		recover()
		println(n)
	}()
	n = 5 // start
	var xs []int
	_ = xs[n] // end
	println(n)
}`},
		{"a callee keeps the address and the block writes through it", `type T struct{ n int }

var held *T

func keep(t *T) { held = t }

func main() {
	var t T
	keep(&t)
	held.n = 1 // start
	println(t.n) // end
}`},
		{"a callee keeps the address and the block copies over its array", `var held []int

func keep(a *[1]int) { held = a[:] }

func main() {
	var a [1]int
	keep(&a)
	copy(held, []int{1}) // start
	println(a[0]) // end
}`},
		{"a raw string", "func main() {\n\tif true {\n\t\tprintln(0) // start\n\t\ts := `a\n\t\tb\n\tc`\n\t\tprintln(s) // end\n\t}\n}"},
		{"a comment of three slashes before a declaration", `func main() {
	println(0) // start
	/// keep:slashes
	const a = 1
	println(a) // end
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
			if strings.Contains(src, "///") && !strings.Contains(string(after), "/// keep") {
				t.Errorf("a comment is changed:\n%s", after)
			}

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

func TestExtractFunctionPassesByValueWhatTheBlockOnlyReads(t *testing.T) {
	src := `package main

type T struct{ n int }

func fill(t *T) { t.n = 1 }

func main() {
	var doc T
	fill(&doc)
	n := doc.n // start
	println(n + doc.n) // end
}
`
	eng, ws := writeExtractWorkspace(t, map[string]string{"main.go": src, "go.mod": "module example.com/x\n\ngo 1.25\n"})
	start, end := markedLines(src)

	plan, err := eng.ExtractFunction(ws, types.ExtractFunctionRequest{
		SourceFile: filepath.Join(ws.RootPath, "main.go"), StartLine: start, EndLine: end, NewFunctionName: "extracted",
	})
	if err != nil {
		t.Fatal(err)
	}

	after, err := NewSerializer().ApplyChangesToContent([]byte(src), plan.Changes)
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(string(after), "func extracted(doc T)") {
		t.Errorf("not passed by value:\n%s", after)
	}
}
