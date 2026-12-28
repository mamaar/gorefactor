package refactor

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/mamaar/gorefactor/pkg/types"
)

// An extraction in a loop keeps what one iteration leaves for another. Each body
// is that of a function and of a method, whose program prints the same after.
func TestExtractKeepsWhatLivesAcrossIterations(t *testing.T) {
	cases := []struct{ name, body string }{
		{"a variable of the for statement, read by the post statement", `for i := 0; i < 5; i++ {
	println(i) // start
	i++ // end
}`},
		{"a variable of the for statement that only the block reads", `for i, sum := 0, 0; i < 3; i++ {
	sum += i // start
	println(sum) // end
}`},
		{"a variable of the for statement that a closure of the iteration keeps", `var fs []func() int
for i := 0; i < 4; i++ {
	fs = append(fs, func() int { return i })
	i++ // start end
}
for _, f := range fs {
	println(f())
}`},
		{"a queue declared before the loop", `queue := []int{1, 2, 3}
for range 3 {
	var v int
	v, queue = queue[0], queue[1:] // start
	println(v) // end
}`},
		{"a flag that the next run reads", `seen := false
for range 3 {
	if seen { // start
		println("again")
	}
	seen = true // end
}`},
		{"range with = over its variables", `var k, v int
for k, v = range []int{4, 5} {
	k += 10 // start
	println(k, v) // end
}
println(k, v)`},
		{"range with = and a count of its own", `var k, n int
for k = range 3 {
	n += k // start
	println(n) // end
}`},
		{"a loop of goto and a label", `queue := []int{1, 2, 3}
rounds := 0
again:
println("round")
println(queue[0]) // start
queue = queue[1:] // end
rounds++
if rounds < 3 {
	goto again
}`},
		{"a loop around a literal", `n := 0
for range 3 {
	func() {
		n++ // start
		println(n) // end
	}()
}`},
		{"a loop in a literal", `f := func() {
	total := 0
	for range 3 {
		total++ // start
		println(total) // end
	}
}
f()
f()`},
		{"a block that is a loop in a loop", `total := 0
for range 2 {
	for range 2 { // start
		total++
		println(total)
	} // end
}`},
		{"an outer variable in nested loops", `total := 0
for range 2 {
	for range 2 {
		total++ // start
		println(total) // end
	}
}`},
		{"a variable of the outer loop in nested loops", `for i := 0; i < 2; i++ {
	got := 0
	for range 3 {
		got += i + 1 // start
		println(got) // end
	}
}`},
		{"a variable of the outer for statement", `for i := 0; i < 6; i++ {
	for range 2 {
		println(i) // start
		i++ // end
	}
}`},
	}

	for _, tc := range cases {
		for _, kind := range []string{"function", "method"} {
			t.Run(tc.name+", "+kind, func(t *testing.T) {
				decl, call := "func run() {", "run()"
				if kind == "method" {
					decl, call = "type T struct{}\n\nfunc (t T) run() {", "T{}.run()"
				}

				src := "package main\n\n" + decl + "\n" + tc.body + "\n}\n\nfunc main() { " + call + " }\n"
				eng, ws := writeExtractWorkspace(t, map[string]string{"main.go": src, "go.mod": "module example.com/x\n\ngo 1.25\n"})
				main := filepath.Join(ws.RootPath, "main.go")
				before := goRun(t, ws.RootPath)
				start, end := markedLines(src)

				var (
					plan *types.RefactoringPlan
					err  error
				)

				if kind == "method" {
					plan, err = eng.ExtractMethod(ws, types.ExtractMethodRequest{
						SourceFile: main, StartLine: start, EndLine: end, NewMethodName: "extracted", TargetStruct: "T",
					})
				} else {
					plan, err = eng.ExtractFunction(ws, types.ExtractFunctionRequest{
						SourceFile: main, StartLine: start, EndLine: end, NewFunctionName: "extracted",
					})
				}

				if err != nil {
					t.Fatal(err)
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
			})
		}
	}
}
