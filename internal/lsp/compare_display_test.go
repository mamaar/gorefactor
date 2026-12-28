package lsp

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/mamaar/gorefactor/pkg/navigation"
)

// placesIn returns a place for each position visit reports of each file.
func placesIn(root string, files map[string]string, visit func(f *ast.File, n ast.Node, add func(token.Pos, string))) []comparedPlace {
	var out []comparedPlace

	for _, path := range slices.Sorted(maps.Keys(files)) {
		content := []byte(files[path])
		fset := token.NewFileSet()

		file, err := parser.ParseFile(fset, path, content, parser.SkipObjectResolution)
		if err != nil {
			panic(err) // the compared files parse
		}

		add := func(pos token.Pos, text string) {
			p := utf16Encoding.position(content, fset.File(pos).Offset(pos))
			name := fmt.Sprintf("%s:%d:%d", strings.TrimPrefix(path, root+string(os.PathSeparator)), p.Line+1, p.Character+1)
			out = append(out, comparedPlace{name: name, identifier: text, params: at(path, p.Line, p.Character)})
		}

		ast.Inspect(file, func(n ast.Node) bool {
			if n != nil {
				visit(file, n, add)
			}

			return true
		})
	}

	return out
}

// switched marks the identifiers that are the x of a type switch.
const switched = "switched "

// switchNames are the identifiers of file that the x of a type switch names.
func switchNames(file *ast.File) map[*ast.Ident]bool {
	out := make(map[*ast.Ident]bool)

	ast.Inspect(file, func(n ast.Node) bool {
		stmt, ok := n.(*ast.TypeSwitchStmt)
		if !ok {
			return true
		}

		assign, ok := stmt.Assign.(*ast.AssignStmt)
		if !ok {
			return true
		}

		x, ok := assign.Lhs[0].(*ast.Ident)
		if !ok {
			return true
		}

		out[x] = true

		ast.Inspect(stmt.Body, func(n ast.Node) bool {
			id, ok := n.(*ast.Ident)
			if ok && id.Name == x.Name {
				out[id] = true
			}

			return true
		})

		return true
	})

	return out
}

// namesAndKeywords are the identifiers, import paths and the keywords that
// highlight what they control.
func namesAndKeywords(root string, files map[string]string) []comparedPlace {
	var (
		file  *ast.File
		names map[*ast.Ident]bool
	)

	return placesIn(root, files, func(f *ast.File, n ast.Node, add func(token.Pos, string)) {
		if f != file {
			file, names = f, switchNames(f)
		}

		switch n := n.(type) {
		case *ast.Ident:
			name := n.Name
			if names[n] {
				name = switched + name
			}

			add(n.Pos(), name)
		case *ast.ImportSpec:
			add(n.Path.Pos(), n.Path.Value)
		case *ast.FuncDecl:
			add(n.Type.Func, "func")
		case *ast.FuncLit:
			add(n.Type.Func, "func")
		case *ast.ReturnStmt:
			add(n.Return, "return")
		case *ast.ForStmt:
			add(n.For, "for")
		case *ast.RangeStmt:
			add(n.For, "for")
		case *ast.SwitchStmt:
			add(n.Switch, "switch")
		case *ast.BranchStmt:
			add(n.TokPos, n.Tok.String())
		}
	})
}

func selectionPlaces(root string, files map[string]string) []comparedPlace {
	out := namesAndKeywords(root, files)
	for i, p := range out {
		out[i].params = map[string]any{"textDocument": p.params["textDocument"], "positions": []any{p.params["position"]}}
	}

	return out
}

const startsLiteral = "{"

// startOf says what an argument starts with: a literal that is no value alone,
// or else the comma before it.
func startOf(arg ast.Expr) string {
	out := ","

	ast.Inspect(arg, func(n ast.Node) bool {
		switch n.(type) {
		case *ast.CompositeLit, *ast.FuncLit, *ast.FuncType:
			if n.Pos() == arg.Pos() {
				out = startsLiteral
			}
		}

		return true
	})

	return out
}

// callPlaces are where each argument of a call starts, asked for by the user:
// gopls says nothing in a string while typing.
func callPlaces(root string, files map[string]string) []comparedPlace {
	out := placesIn(root, files, func(_ *ast.File, n ast.Node, add func(token.Pos, string)) {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return
		}

		first := "("
		if len(call.Args) > 0 && call.Args[0].Pos() == call.Lparen+1 && startOf(call.Args[0]) == startsLiteral {
			first = startsLiteral
		}

		add(call.Lparen+1, first)

		for _, arg := range call.Args[min(1, len(call.Args)):] {
			add(arg.Pos(), startOf(arg))
		}
	})
	for _, p := range out {
		p.params["context"] = map[string]any{"triggerKind": invoked}
	}

	return out
}

func wholeRanges(root string, files map[string]string) []comparedPlace {
	out := wholeFiles(root, files)
	for i, path := range slices.Sorted(maps.Keys(files)) {
		out[i].params["range"] = span{End: position{Line: strings.Count(files[path], "\n")}}
	}

	return out
}

func decodedInto(t *testing.T, result json.RawMessage, out any) {
	t.Helper()

	err := json.Unmarshal(result, out)
	if err != nil {
		t.Fatalf("%v: %s", err, result)
	}
}

func rangeText(r span) string {
	return fmt.Sprintf("%d:%d-%d:%d", r.Start.Line+1, r.Start.Character+1, r.End.Line+1, r.End.Character+1)
}

func highlightAnswer(t *testing.T, _ string, result json.RawMessage) []string {
	t.Helper()

	var found []documentHighlight

	decodedInto(t, result, &found)

	var out []string
	for _, h := range found {
		out = append(out, fmt.Sprintf("%s %d", rangeText(h.Range), h.Kind))
	}

	slices.Sort(out)

	return out
}

func selectionAnswer(t *testing.T, _ string, result json.RawMessage) []string {
	t.Helper()

	var found []selectionRange

	decodedInto(t, result, &found)

	var out []string

	for _, first := range found {
		for r := &first; r != nil; r = r.Parent {
			out = append(out, rangeText(r.Range))
		}
	}

	return out
}

func signatureHelpAnswer(t *testing.T, _ string, result json.RawMessage) []string {
	t.Helper()

	var found signatureHelp

	decodedInto(t, result, &found)

	var out []string

	for _, s := range found.Signatures {
		active := "none"
		if found.ActiveParameter != nil {
			active = fmt.Sprint(*found.ActiveParameter)
		}

		out = append(out, s.Label+" @"+active)
	}

	return out
}

// listAnswer is a line for each item of a list, as the server wrote it.
func listAnswer(t *testing.T, _ string, result json.RawMessage) []string {
	t.Helper()

	var found []map[string]any

	decodedInto(t, result, &found)

	var out []string

	for _, item := range found {
		line, err := json.Marshal(item) // with its keys in order
		if err != nil {
			t.Fatal(err)
		}

		out = append(out, string(line))
	}

	slices.Sort(out)

	return out
}

func hintAnswer(t *testing.T, _ string, result json.RawMessage) []string {
	t.Helper()

	var found []struct {
		Position position        `json:"position"`
		Label    json.RawMessage `json:"label"`
	}

	decodedInto(t, result, &found)

	var out []string

	for _, h := range found {
		var (
			label string
			parts []struct {
				Value string `json:"value"`
			}
		)

		if json.Unmarshal(h.Label, &label) != nil {
			decodedInto(t, h.Label, &parts)

			for _, p := range parts {
				label += p.Value
			}
		}

		out = append(out, fmt.Sprintf("%d:%d %s", h.Position.Line+1, h.Position.Character+1, label))
	}

	slices.Sort(out)

	return out
}

func tokenAnswer(t *testing.T, _ string, result json.RawMessage) []string {
	t.Helper()

	var found semanticTokens

	decodedInto(t, result, &found)

	var (
		out  []string
		last position
	)

	for i := 0; i+4 < len(found.Data); i += 5 {
		if found.Data[i] > 0 {
			last.Character = 0
		}

		last.Line += found.Data[i]
		last.Character += found.Data[i+1]

		line := fmt.Sprintf("%d:%d+%d %s", last.Line+1, last.Character+1, found.Data[i+2], navigation.TokenKinds[found.Data[i+3]])

		for bit, modifier := range navigation.TokenModifiers {
			if found.Data[i+4]&(1<<bit) != 0 {
				line += " " + modifier
			}
		}

		out = append(out, line)
	}

	return out
}
