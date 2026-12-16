package tests_test

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func names(items []unusedItemJSON) []string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, it.Name)
	}

	slices.Sort(out)

	return out
}

func TestUnused_ConstantWhoseValueMayArriveAtRunTimeIsPossiblyUsed(t *testing.T) {
	const decode = "func decode[T any](b []byte) T { var v T; _ = json.Unmarshal(b, &v); return v }\n"

	tests := map[string]string{
		"converted":                         "func main() { _ = kind(os.Args[0]) }",
		"converted number":                  "type num int\n\nconst seen num = 4\n\nfunc main() { _ = num(len(os.Args)) }",
		"decoded field":                     "type row struct{ K kind }\n\nfunc main() { var r row; _ = json.Unmarshal(nil, &r) }",
		"decoded nested field":              "type in struct{ K map[string][]*kind }\n\ntype row struct{ In []in }\n\nfunc main() { var r row; _ = json.Unmarshal(nil, &r) }",
		"decoded embedded field":            "type base struct{ K kind }\n\ntype row struct{ base }\n\nfunc main() { var r row; _ = json.Unmarshal(nil, &r) }",
		"decoded under other tag":           "type row struct{ K kind `json:\"-\" db:\"k\"` }\n\nfunc main() { var r row; _ = json.Unmarshal(nil, &r) }",
		"scanned":                           "func main() { var k kind; _, _ = fmt.Sscan(os.Args[0], &k) }",
		"through a wrapper":                 "func read(v any) { _ = json.Unmarshal(nil, v) }\n\nfunc main() { var k kind; read(&k) }",
		"through a type argument":           decode + "func main() { _ = decode[struct{ K kind }](nil) }",
		"through an inferred type argument": "func into[T any](v T) { _ = json.Unmarshal(nil, &v) }\n\nfunc main() { var k kind; into(k) }",
		"through nested type arguments":     decode + "func list[E any](b []byte) []E { return decode[[]E](b) }\n\nfunc main() { _ = list[kind](nil) }",
		"through a generic type's method": "type store[T any] struct{}\n\nfunc (s store[R]) load() R { var v R; _ = json.Unmarshal(nil, &v); return v }\n\n" +
			"func main() { _ = store[kind]{}.load() }",
		"through a converting type argument": "func parse[T ~string](s string) T { return T(s) }\n\nfunc main() { _ = parse[kind](os.Args[0]) }",
		"through an outside generic":         "func main() { _ = reflect.TypeFor[kind]() }",
	}
	for name, body := range tests {
		t.Run(name, func(t *testing.T) {
			if !strings.Contains(body, "const seen") {
				body = "type kind string\n\nconst seen kind = \"seen\"\n\n" + body
			}

			out, _ := callUnused(t, map[string]any{"include_exported": true}, map[string]string{"main.go": "package main\n\n" + importsFor(body) + body + "\n"})

			if got := names(out.PossiblyUsed); !slices.Equal(got, []string{"seen"}) {
				t.Fatalf("possibly_used = %v (unused %v), want seen", got, names(out.Unused))
			}

			item := out.PossiblyUsed[0]
			if item.SafeToDelete || item.PossibleUse == nil || filepath.Base(item.PossibleUse.File) != "main.go" || item.PossibleUse.Line == 0 || !strings.Contains(item.PossibleUse.Reason, "run time") {
				t.Errorf("finding = %+v with use %+v, want it unsafe with a site in main.go", item, item.PossibleUse)
			}
		})
	}
}

func TestUnused_ConstantNoRunTimeValueCanEqualIsUnused(t *testing.T) {
	tests := map[string]string{
		"never converted":                "func main() { var k kind; _ = k }",
		"constant converted":             "func main() { _ = kind(\"other\") }",
		"same type converted":            "func main() { var k kind; _ = kind(k) }",
		"field ignored by decoder":       "type row struct{ K kind `json:\"-\"` }\n\nfunc main() { var r row; _ = json.Unmarshal(nil, &r) }",
		"field out of reach":             "type row struct{ k kind }\n\nfunc main() { var r row; _ = json.Unmarshal(nil, &r); _ = r.k }",
		"passed by value":                "func main() { var k kind; fmt.Println(k) }",
		"pointer satisfies an interface": "type row struct{ K kind }\n\nfunc (*row) Error() string { return \"\" }\n\nfunc main() { var err error = &row{}; _ = err }",
		"untyped constant":               "func main() { var k kind; _ = json.Unmarshal(nil, &k) }\n\nconst seen = \"seen\"",
		"type from elsewhere":            "const seen time.Duration = 5\n\nfunc main() { _ = time.Duration(len(os.Args)) }",
	}
	for name, body := range tests {
		t.Run(name, func(t *testing.T) {
			if strings.Contains(body, "const seen") {
				body = "type kind string\n\n" + body
			} else {
				body = "type kind string\n\nconst seen kind = \"seen\"\n\n" + body
			}

			out, _ := callUnused(t, nil, map[string]string{"main.go": "package main\n\n" + importsFor(body) + body + "\n"})

			if !slices.Contains(names(out.Unused), "seen") || len(out.PossiblyUsed) != 0 {
				t.Errorf("unused = %v, possibly_used = %v, want seen unused", names(out.Unused), names(out.PossiblyUsed))
			}
		})
	}
}

func TestUnused_RunTimeValueInTestOrDeadCodeDoesNotCount(t *testing.T) {
	out, _ := callUnused(t, nil, map[string]string{
		"main.go":      "package main\n\ntype kind string\n\nconst seen kind = \"seen\"\n\nfunc main() { var k kind; _ = k }\n\nfunc dead(s string) kind { return kind(s) }\n",
		"main_test.go": "package main\n\nimport \"testing\"\n\nfunc TestKind(t *testing.T) { _ = kind(t.Name()) }\n",
	})

	if got := names(out.Unused); !slices.Equal(got, []string{"dead", "seen"}) || len(out.PossiblyUsed) != 0 {
		t.Errorf("unused = %v, possibly_used = %v, want dead and seen unused", got, names(out.PossiblyUsed))
	}
}

const kindSrc = "package main\n\nimport \"os\"\n\ntype kind string\n\nconst (\n\tseen  kind = \"seen\"\n\tother kind = \"other\"\n)\n\nfunc parse(s string) kind { return kind(s) }\n"

func TestSafeDelete_ConstantWhoseValueMayArriveAtRunTimeNeedsForce(t *testing.T) {
	src := kindSrc + "\nfunc main() { _ = parse(os.Args[0]) }\n"
	dir, sess := batchSession(t, map[string]string{"main.go": src})
	args := map[string]any{"symbol": "seen", "source_file": "main.go"}

	res := callTool(t, sess, "safe_delete", args)
	if !res.IsError || !strings.Contains(errText(res), "main.go:12") || !strings.Contains(errText(res), "run time") {
		t.Fatalf("want a refusal naming main.go:12, got error=%v: %s", res.IsError, errText(res))
	}

	msg := batchError(t, sess, batchArgs(false, sdStep("seen", "main.go")))
	if !strings.Contains(msg, "main.go:12") || !strings.Contains(msg, "run time") {
		t.Errorf("batch refusal does not name the conversion: %s", msg)
	}

	assertFileUnchanged(t, dir, "main.go", src)

	args["force"] = true
	callJSON(t, sess, "safe_delete", args)
	assertFileOmits(t, dir, "main.go", "seen")
	goVets(t, dir, "")
}

func TestBatchSafeDelete_ConstantGoesWithTheCodeThatConvertsToItsType(t *testing.T) {
	src := kindSrc + "\nfunc main() { _ = os.Args }\n"
	dir, sess := batchSession(t, map[string]string{"main.go": src})

	steps := []string{}
	for _, symbol := range []string{"seen", "other", "parse", "kind"} {
		steps = append(steps, sdStep(symbol, "main.go"))
	}

	callJSON(t, sess, "batch_operations", batchArgs(false, steps...))
	assertFileOmits(t, dir, "main.go", "kind")
	goVets(t, dir, "")
}

// importsFor returns an import block for the packages body selects from.
func importsFor(body string) string {
	var b strings.Builder

	for _, path := range []string{"encoding/json", "fmt", "os", "reflect", "time"} {
		if strings.Contains(body, filepath.Base(path)+".") {
			fmt.Fprintf(&b, "import %q\n\n", path)
		}
	}

	return b.String()
}
