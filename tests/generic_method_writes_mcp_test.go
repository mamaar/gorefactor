package tests_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mamaar/gorefactor/tests/mcptest"
)

const genericList = `package p

type Store[T any] interface{ Save(T) }

type List[T any] struct{ items []T }

func (l *List[T]) Save(x T) { l.items = append(l.items, x) }

func (l *List[T]) Len() int { return len(l.items) }

func (l *List[T]) Unused() {}

func (l List[T]) Num(x T) T { return id(x) }

func id[T any](x T) T { return x }

func Use() (int, int64) {
	var l List[int64]
	l.Save(1)
	return l.Len(), l.Num(5)
}

var _ Store[int] = &List[int]{}
`

// writeGeneric runs tool on a workspace holding genericList and fails when what
// is left does not compile.
func writeGeneric(t *testing.T, tool string, args map[string]any) (refusal, source string) {
	t.Helper()

	dir := writeInlineWorkspace(t, map[string]string{"p/p.go": genericList})

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	res, text := sdCall(t, sess, tool, args)
	if res.IsError {
		refusal = text
	}

	cmd := exec.Command("go", "vet", "./...")
	cmd.Dir = dir

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Errorf("%s left code that does not compile: %s", tool, out)
	}

	content, err := os.ReadFile(filepath.Join(dir, "p/p.go"))
	if err != nil {
		t.Fatal(err)
	}

	return refusal, string(content)
}

func TestGenericTypeMethod_RewritesThatAreNotSupportedAreRefused(t *testing.T) {
	const unsupported = "methods of generic types are not supported"

	for name, tc := range map[string]struct {
		tool string
		args map[string]any
		want string
	}{
		"rename":                       {"rename_method", map[string]any{"type_name": "List", "method_name": "Len", "new_method_name": "Size"}, unsupported},
		"rename through the interface": {"rename_method", map[string]any{"type_name": "Store", "method_name": "Save", "new_method_name": "Put"}, unsupported},
		"change_signature": {"change_signature", map[string]any{
			"function_name": "List.Len", "source_file": "p/p.go", "subcommand": "add_param",
			"params": []map[string]any{{"name": "n", "type": "int"}}, "default_value": "0",
		}, "has a generic receiver, which change_signature does not support"},
		"propagated delete": {"safe_delete", map[string]any{"symbol": "List.Unused", "source_file": "p/p.go", "propagate": true}, unsupported},
	} {
		t.Run(name, func(t *testing.T) {
			refusal, source := writeGeneric(t, tc.tool, tc.args)
			if !strings.Contains(refusal, tc.want) || source != genericList {
				t.Errorf("want a refusal saying %q and no change, got %q", tc.want, refusal)
			}
		})
	}
}

func TestGenericTypeMethod_RewritesThatAreSupportedCompile(t *testing.T) {
	for name, tc := range map[string]struct {
		tool string
		args map[string]any
		gone string // from the file that declared it
	}{
		"safe_delete":   {"safe_delete", map[string]any{"symbol": "List.Unused", "source_file": "p/p.go"}, "Unused"},
		"inline_method": {"inline_method", map[string]any{"method_name": "Num", "source_struct": "List"}, "l.Num(5)"},
		"move to another file": {"move_symbol", map[string]any{
			"symbol": "List.Len", "from_package": "p", "to_package": "p", "to_file": "p/len.go",
		}, ") Len()"},
	} {
		t.Run(name, func(t *testing.T) {
			refusal, source := writeGeneric(t, tc.tool, tc.args)
			if refusal != "" || strings.Contains(source, tc.gone) {
				t.Errorf("refusal %q, file:\n%s", refusal, source)
			}
		})
	}
}
