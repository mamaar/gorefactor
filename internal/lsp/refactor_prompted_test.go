package lsp

import (
	"encoding/json"
	"io"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// promptingClient starts a client that resolves actions, applies edits, does
// file operations and asks for the input types given.
func promptingClient(t *testing.T, root string, inputTypes ...string) *client {
	t.Helper()

	c := connect(t)

	r := c.ask(t, "initialize", map[string]any{
		"rootUri": uriOf(root),
		"capabilities": map[string]any{
			"textDocument": map[string]any{"codeAction": map[string]any{
				"resolveSupport": map[string]any{"properties": []string{"edit"}},
			}},
			"workspace": map[string]any{"applyEdit": true, "workspaceEdit": map[string]any{
				"documentChanges": true, "resourceOperations": []string{"create", "rename", "delete"},
			}},
			"experimental": map[string]any{"interactiveResolve": map[string]any{"inputTypes": inputTypes}},
		},
	})
	if r.Error != nil {
		t.Fatal(r.Error)
	}

	c.send(t, map[string]any{"method": "initialized", "params": map[string]any{}})

	return c
}

// prompting is a marked module opened by a prompting client.
type prompting struct {
	c      *client
	root   string
	path   string // of the marked file
	texts  map[string]string
	within span
}

func prompted(t *testing.T, files map[string]string) *prompting {
	t.Helper()

	texts, name, within := marking(t, files)
	root := writeTree(t, texts)
	p := &prompting{c: promptingClient(t, root, "string", "enum"), root: root, path: filepath.Join(root, name), texts: texts, within: within}
	p.c.openText(t, p.path, "go", texts[name])

	return p
}

// command returns the command of the action of kind, or nil.
func (p *prompting) command(t *testing.T, kind string) *command {
	t.Helper()

	for _, a := range p.c.actionsAt(t, p.path, p.within, kind) {
		if a.Kind == kind {
			return a.Command
		}
	}

	return nil
}

func (p *prompting) offered(t *testing.T, kind string) *command {
	t.Helper()

	c := p.command(t, kind)
	if c == nil {
		t.Fatalf("no %s is offered", kind)
	}

	return c
}

// params are those of command/resolve and workspace/executeCommand.
func params(c *command, answers ...formAnswer) map[string]any {
	out := map[string]any{"command": c.Command, "arguments": c.Arguments}
	if len(answers) > 0 {
		out["formAnswers"] = answers
	}

	return out
}

func (p *prompting) resolve(t *testing.T, c *command, answers ...formAnswer) promptedParams {
	t.Helper()
	return replied[promptedParams](t, p.c.ask(t, "command/resolve", params(c, answers...)))
}

// execute runs the command and answers what the server asks to apply with applied.
func (p *prompting) execute(t *testing.T, c *command, applied bool, answers ...formAnswer) (*workspaceEdit, reply) {
	t.Helper()

	p.c.lastID++
	p.c.send(t, map[string]any{"id": p.c.lastID, "method": "workspace/executeCommand", "params": params(c, answers...)})

	var edit *workspaceEdit

	for {
		r := p.c.receive(t)

		switch r.Method {
		case "workspace/applyEdit":
			var asked struct {
				Edit workspaceEdit `json:"edit"`
			}

			err := json.Unmarshal(r.Params, &asked)
			if err != nil {
				t.Fatal(err)
			}

			edit = &asked.Edit

			// The client may tell of its edits before it answers.
			p.c.change(t, p.path, "package changed\n")
			p.c.send(t, map[string]any{"id": r.ID, "result": map[string]any{"applied": applied, "failureReason": "no room"}})
		case "":
			if r.ID == p.c.lastID {
				return edit, r
			}
		}
	}
}

func values(f formField) []string {
	var out []string

	for _, e := range f.Type.Entries {
		out = append(out, e.Value)
	}

	return out
}

const (
	moveKind      = "refactor.move.symbol"
	implementKind = "refactor.rewrite.implementInterface"
)

var movableModule = map[string]string{
	"a/a.go": "package a\n\n// F does.\nfunc |F() {}\n\nfunc G() { F() }\n",
	"b/b.go": "package b\n",
	// Which imports a, that will have to import where F goes.
	"c/c.go":            "package c\n\nimport \"example.com/a/a\"\n\nvar _ = a.G\n",
	"d/internal/e/e.go": "package e\n",
	"cmd/main.go":       "package main\n\nfunc main() {}\n",
}

func TestServe_MoveSymbolIsPromptedFor(t *testing.T) {
	p := prompted(t, movableModule)
	offered := p.offered(t, moveKind)

	asked := p.resolve(t, offered)
	if len(asked.FormFields) != 1 {
		t.Fatalf("asked %+v", asked)
	}

	field := asked.FormFields[0]
	if field.ID != "package" || field.Type.Kind != "enum" || !field.Required || field.Error != "" {
		t.Errorf("field = %+v", field)
	}

	// Neither c, which closes a cycle, the hidden internal one, main nor a itself.
	if got := values(field); !slices.Equal(got, []string{"example.com/a/b"}) {
		t.Fatalf("entries = %v", got)
	}

	answer := formAnswer{ID: "package", Value: "example.com/a/b"}

	answered := p.resolve(t, offered, answer)
	if len(answered.FormFields) != 0 || len(answered.FormAnswers) != 1 {
		t.Fatalf("answered %+v", answered)
	}

	edit, r := p.execute(t, offered, true, answer)
	if r.Error != nil {
		t.Fatal(r.Error)
	}

	out, _ := operated(t, edit, p.root, p.texts)
	contains(t, "a", out["a/a.go"], "func G() { b.F() }")
	contains(t, "b", out["b/b.go"], "// F does.\nfunc F() {}")
}

func TestServe_AnEditTheClientDoesNotApplyFailsTheCommand(t *testing.T) {
	p := prompted(t, movableModule)
	offered := p.offered(t, moveKind)

	_, r := p.execute(t, offered, false, formAnswer{ID: "package", Value: "example.com/a/b"})
	if r.Error == nil || !strings.Contains(r.Error.Message, "no room") {
		t.Errorf("reply = %+v", r.Error)
	}
}

func TestServe_AnswersThatAreNotEntriesAreRefused(t *testing.T) {
	p := prompted(t, movableModule)
	offered := p.offered(t, moveKind)

	got := p.resolve(t, offered, formAnswer{ID: "package", Value: "example.com/a/c"})
	if len(got.FormFields) != 1 || !strings.Contains(got.FormFields[0].Error, "example.com/a/c") {
		t.Errorf("resolved = %+v", got)
	}

	for name, answers := range map[string][]formAnswer{
		"none":     nil,
		"no entry": {{ID: "package", Value: "../../etc"}},
		"a number": {{ID: "package", Value: 1}},
		"unknown":  {{ID: "other", Value: "example.com/a/b"}},
		"twice":    {{ID: "package", Value: "example.com/a/b"}, {ID: "package", Value: "example.com/a/b"}},
	} {
		edit, r := p.execute(t, offered, true, answers...)
		if edit != nil || r.Error == nil {
			t.Errorf("%s: edit %v, error %v", name, edit, r.Error)
		}
	}
}

func TestServe_PromptedCommandsHoldOnlyForTheTextOfTheOffer(t *testing.T) {
	p := prompted(t, movableModule)
	offered := p.offered(t, moveKind)
	answer := formAnswer{ID: "package", Value: "example.com/a/b"}

	p.resolve(t, offered, answer)
	p.c.change(t, p.path, p.texts["a/a.go"]+"\n// more\n")

	r := p.c.ask(t, "command/resolve", params(offered))
	if r.Error == nil || r.Error.Code != codeContentModified {
		t.Errorf("resolve: %+v", r.Error)
	}

	edit, r := p.execute(t, offered, true, answer)
	if edit != nil || r.Error == nil || r.Error.Code != codeContentModified {
		t.Errorf("execute: edit %v, error %+v", edit, r.Error)
	}
}

func TestServe_PromptsNeedAClientThatAsks(t *testing.T) {
	texts, name, within := marking(t, movableModule)
	root := writeTree(t, texts)

	for _, inputTypes := range [][]string{nil, {"string"}, {"enum"}} {
		c := promptingClient(t, root, inputTypes...)

		for _, a := range c.actionsAt(t, filepath.Join(root, name), within) {
			if a.Command != nil {
				t.Errorf("%v: offered %s", inputTypes, a.Title)
			}
		}
	}
}

// moveRefusal returns why the move of the marked name to the package is refused.
func moveRefusal(t *testing.T, p *prompting, to string) string {
	t.Helper()

	offered := p.offered(t, moveKind)
	got := p.resolve(t, offered, formAnswer{ID: "package", Value: to})

	if len(got.FormFields) != 1 || got.FormFields[0].Error == "" {
		t.Fatalf("not refused: %+v", got)
	}

	edit, r := p.execute(t, offered, true, formAnswer{ID: "package", Value: to})
	if edit != nil || r.Error == nil {
		t.Errorf("execute: edit %v, error %v", edit, r.Error)
	}

	return got.FormFields[0].Error
}

func TestServe_MovingTheLastFileOfABlankImportedPackageIsRefused(t *testing.T) {
	for name, importer := range map[string]string{
		"a string":                  "package c\n\nimport _ \"example.com/a/a\"\n",
		"backquotes":                "package c\n\nimport _ `example.com/a/a`\n",
		"a file that nothing builds": "//go:build ignore\n\npackage c\nimport _ \"example.com/a/a\"\n",
	} {
		t.Run(name, func(t *testing.T) {
			p := prompted(t, map[string]string{
				"a/a.go": "package a\n\nfunc |F() {}\n",
				"b/b.go": "package b\n",
				"c/c.go": importer,
				"c/d.go": "package c\n",
			})

			got := moveRefusal(t, p, "example.com/a/b")
			contains(t, "reason", got, "c/c.go:", "a/a.go")
		})
	}
}

func TestServe_MovingAVariableThatDependsOnWhenItIsInitializedIsRefused(t *testing.T) {
	for name, tc := range map[string]struct{ src, why string }{
		"reads what init writes": {
			"package a\n\nimport \"fmt\"\n\nvar |V = fmt.Sprint(N)\n\nvar N = 1\n\nfunc init() { N = 2 }\n",
			"fmt.Sprint(N) may do something when V is initialized at a.go:5",
		},
		"read by a staying initializer": {
			"package a\n\nvar x = load()\n\nvar y = other()\n\nvar |N = 1\n\nfunc load() int { println(N); return 0 }\n\nfunc other() int { println(); return 0 }\n",
			"x at a.go:3 would be initialized before y at a.go:5",
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := prompted(t, map[string]string{"a/a.go": tc.src, "b/b.go": "package b\n"})
			contains(t, "reason", moveRefusal(t, p, "example.com/a/b"), tc.why)
		})
	}
}

func TestServe_MovingOutOfAConstrainedFileIsRefused(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"a suffix": {"a/a_" + runtime.GOOS + ".go": "package a\n\nfunc |F() {}\n", "a/w.go": "package a\n"},
		"a tag":    {"a/c.go": "//go:build " + runtime.GOOS + "\n\npackage a\n\nfunc |F() {}\n"},
		"a method of the type": {
			"a/a.go":                        "package a\n\ntype |F int\n",
			"a/a_" + runtime.GOOS + ".go": "package a\n\nfunc (F) M() {}\n",
		},
	} {
		t.Run(name, func(t *testing.T) {
			files["b/b.go"] = "package b\n"
			p := prompted(t, files)
			contains(t, "reason", moveRefusal(t, p, "example.com/a/b"), "cannot move F", ".go has a build constraint")
		})
	}
}

// The doc of a group stays with those left in it.
func TestServe_MovingOutOfAGroupKeepsItsDoc(t *testing.T) {
	p := prompted(t, map[string]string{
		"a/a.go": "package a\n\n// Both.\ntype (\n\t|A int\n\tB int\n)\n",
		"b/b.go": "package b\n",
	})
	offered := p.offered(t, moveKind)

	edit, r := p.execute(t, offered, true, formAnswer{ID: "package", Value: "example.com/a/b"})
	if r.Error != nil {
		t.Fatal(r.Error)
	}

	out, _ := operated(t, edit, p.root, p.texts)
	contains(t, "a", out["a/a.go"], "// Both.\ntype (\n\tB int\n)")
	contains(t, "b", out["b/b.go"], "type A int")
}

// What no target could cure is said before anything is asked.
func TestServe_AMoveThatCannotGoAnywhereSaysWhyWhenResolved(t *testing.T) {
	for name, tc := range map[string]struct {
		files map[string]string
		why   string
	}{
		"helper": {map[string]string{"a/a.go": "package a\n\nfunc |F() { helper() }\n\nfunc helper() {}\n", "b/b.go": "package b\n"}, "helper"},
		"no package": {map[string]string{"a/a.go": "package a\n\nfunc |F() {}\n"}, "no other package"},
		"broken":     {map[string]string{"a/a.go": "package a\n\nfunc |F() {}\n", "a/b.go": "package a\n\nfunc g() { F( }\n", "b/b.go": "package b\n"}, "syntax error"},
	} {
		p := prompted(t, tc.files)

		r := p.c.ask(t, "command/resolve", params(p.offered(t, moveKind)))
		if r.Error == nil || r.Error.Code != codeRequestFailed || !strings.Contains(r.Error.Message, tc.why) {
			t.Errorf("%s: %s %+v", name, r.Result, r.Error)
		}
	}
}

func TestServe_NoMoveIsOfferedWhereItWouldBeRefused(t *testing.T) {
	for name, src := range map[string]string{
		"a method":    "package a\n\ntype T int\n\nfunc (T) |f() {}\n",
		"main":        "package main\n\nfunc |main() {}\n",
		"init":        "package a\n\nfunc |init() {}\n",
		"a local":     "package a\n\nfunc f() {\n\t|x := 1\n\t_ = x\n}\n",
		"a use":       "package a\n\nfunc f() {}\n\nfunc g() { |f() }\n",
		"an embed":    "package a\n\nimport _ \"embed\"\n\n//go:embed x\nvar |x string\n",
		"a generated": "// Code generated by x. DO NOT EDIT.\n\npackage a\n\nfunc |F() {}\n",
	} {
		p := prompted(t, map[string]string{"a.go": src})
		if c := p.command(t, moveKind); c != nil {
			t.Errorf("%s: offered", name)
		}
	}
}

var implementable = map[string]string{
	"a/a.go": `package a

import (
	"io"

	"example.com/a/b"
)

type |T struct{}

func (T) Close() error { return nil }

type local interface{ run() }

type done interface{ Close() error }

type clash interface {
	Close()
	Other()
}

var _ io.Reader
var _ b.Shape
`,
	"b/b.go": `package b

type Shape interface{ Area() float64 }

type hidden interface{ Area() float64 }

type Sealed interface{ seal() }

type Number interface{ ~int }

type Set[E any] interface{ Has(E) bool }

type Any interface{}
`,
}

func TestServe_ImplementInterfaceIsPromptedFor(t *testing.T) {
	p := prompted(t, implementable)
	offered := p.offered(t, implementKind)

	asked := p.resolve(t, offered)
	if len(asked.FormFields) != 1 || asked.FormFields[0].ID != "interface" {
		t.Fatalf("asked %+v", asked)
	}

	got := values(asked.FormFields[0])
	for _, want := range []string{"example.com/a/a.local", "example.com/a/b.Shape", "io.Reader", "io.ReadCloser", "error"} {
		if !slices.Contains(got, want) {
			t.Errorf("%s is missing from %v", want, got)
		}
	}

	// Which T has, cannot have or cannot name.
	for _, not := range []string{
		"example.com/a/a.done", "example.com/a/a.clash", "io.Closer", "example.com/a/b.hidden",
		"example.com/a/b.Sealed", "example.com/a/b.Number", "example.com/a/b.Set", "example.com/a/b.Any",
	} {
		if slices.Contains(got, not) {
			t.Errorf("%s is offered", not)
		}
	}

	edit, r := p.execute(t, offered, true, formAnswer{ID: "interface", Value: "io.ReadCloser"})
	if r.Error != nil {
		t.Fatal(r.Error)
	}

	out, _ := operated(t, edit, p.root, p.texts)
	contains(t, "a", out["a/a.go"], "func (t T) Read(p []byte) (n int, err error) {")
}

// The entry means the standard package, whatever else the file imports as io.
func TestServe_ImplementInterfaceTakesTheExactPackage(t *testing.T) {
	p := prompted(t, map[string]string{
		"a.go":    "package a\n\nimport \"example.com/a/io\"\n\nvar _ io.Reader\n\ntype |T int\n",
		"b.go":    "package a\n\nimport std \"io\"\n\nvar _ std.Closer\n",
		"io/i.go": "package io\n\ntype Reader interface{ Mine() }\n",
	})
	offered := p.offered(t, implementKind)

	edit, r := p.execute(t, offered, true, formAnswer{ID: "interface", Value: "io.Reader"})
	if r.Error != nil {
		t.Fatal(r.Error)
	}

	out, _ := operated(t, edit, p.root, p.texts)
	contains(t, "a", out["a.go"], "Read(p []byte)")
}

func TestServe_ATypeThatImplementsEverythingIsAskedNothing(t *testing.T) {
	p := prompted(t, map[string]string{"a.go": "package a\n\ntype |T struct{}\n\nfunc (T) Error() string { return \"\" }\n"})

	r := p.c.ask(t, "command/resolve", params(p.offered(t, implementKind)))
	if r.Error == nil || r.Error.Code != codeRequestFailed {
		t.Errorf("reply = %s %+v", r.Result, r.Error)
	}
}

func TestServe_AClientThatLeavesInsteadOfApplyingIsNotWaitedFor(t *testing.T) {
	p := prompted(t, movableModule)
	offered := p.offered(t, moveKind)

	p.c.lastID++
	p.c.send(t, map[string]any{
		"id": p.c.lastID, "method": "workspace/executeCommand",
		"params": params(offered, formAnswer{ID: "package", Value: "example.com/a/b"}),
	})

	for p.c.receive(t).Method != "workspace/applyEdit" { //nolint:revive // until it asks
	}

	_ = p.c.in.Close()

	// The refusal that follows has to be read.
	go func() { _, _ = p.c.out.WriteTo(io.Discard) }()

	select {
	case err := <-p.c.served:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the server still waits for an answer")
	}
}

func TestServe_PromptingIsAdvertisedAndNeedsNoResolvingClient(t *testing.T) {
	texts, name, within := marking(t, movableModule)
	root := writeTree(t, texts)

	c := connect(t)
	r := c.ask(t, "initialize", map[string]any{
		"rootUri": uriOf(root),
		"capabilities": map[string]any{
			"workspace":    map[string]any{"applyEdit": true},
			"experimental": map[string]any{"interactiveResolve": map[string]any{"inputTypes": []string{"string", "enum"}}},
		},
	})
	contains(t, "capabilities", string(r.Result),
		`"interactiveResolveProvider":{"kinds":["command"]}`, moveSymbolCommand, implementInterfaceCommand, `"refactor.move"`)
	c.send(t, map[string]any{"method": "initialized", "params": map[string]any{}})

	// Offered unasked, though such a client is given no other refactoring so.
	actions := c.actionsAt(t, filepath.Join(root, name), within)
	pick(t, actions, "Move F to another package…")
}

// A pointer type can be given no methods.
func TestServe_ImplementInterfaceIsNotOfferedOnAPointerType(t *testing.T) {
	for _, src := range []string{"type |P *int\n", "type |P (*struct{ n int })\n", "type (\n\t|P *int\n\tQ int\n)\n"} {
		p := prompted(t, map[string]string{"a.go": "package a\n\n" + src})
		if c := p.command(t, implementInterfaceKind); c != nil {
			t.Errorf("%q: offered", src)
		}
	}
}
