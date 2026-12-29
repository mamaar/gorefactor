package lsp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/navigation"
	"github.com/mamaar/gorefactor/pkg/refactor"
	"github.com/mamaar/gorefactor/pkg/types"
)

// Some actions need to be told something. They run a command whose questions
// the client asks through command/resolve, as gopls does, before it executes it.

const (
	commandResolveMethod = "command/resolve"

	moveSymbolCommand         = "gorefactor.moveSymbol"
	implementInterfaceCommand = "gorefactor.implementInterface"

	refactorMove           = "refactor.move"
	moveSymbolKind         = refactorMove + ".symbol"
	implementInterfaceKind = refactorRewrite + ".implementInterface"
)

// promptedKinds is the kind of action that runs each prompted command.
var promptedKinds = map[string]string{
	moveSymbolCommand:         moveSymbolKind,
	implementInterfaceCommand: implementInterfaceKind,
}

func isPrompted(kind string) bool {
	return kind == moveSymbolKind || kind == implementInterfaceKind
}

// runsPrompted reports whether params run a prompted command.
func runsPrompted(params json.RawMessage) bool {
	var p commandParams

	err := json.Unmarshal(params, &p)

	return err == nil && promptedKinds[p.Command] != ""
}

// question is what a prompted command asks: one of a list.
type question struct {
	command, id, text string
	// none says why there is nothing to choose.
	none    string
	choices func(engine *refactor.DefaultEngine, ws *types.Workspace) ([]choice, error)
}

// choice is an entry of the list and what picking it plans.
type choice struct {
	value string
	plan  planner
}

// offer is the argument of a prompted command: where its action was offered and
// for what text.
type offer struct {
	URI   string `json:"uri"`
	Range span   `json:"range"`
	Hash  string `json:"hash"`
}

func hashOf(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

func promptedAction(kind string, r *refactoring, uri string, within span, content []byte) codeAction {
	arguments := []any{offer{URI: uri, Range: within, Hash: hashOf(content)}}

	return codeAction{Title: r.title, Kind: kind, Command: &command{Title: r.title, Command: r.asks.command, Arguments: arguments}}
}

type commandParams struct {
	Command     string            `json:"command"`
	Arguments   []json.RawMessage `json:"arguments"`
	FormAnswers []formAnswer      `json:"formAnswers,omitempty"`
}

// promptedParams is the reply of command/resolve: form fields while there is
// something to ask.
type promptedParams struct {
	commandParams

	FormFields []formField `json:"formFields,omitempty"`
}

type formField struct {
	ID          string    `json:"id"`
	Description string    `json:"description"`
	Type        fieldType `json:"type"`
	Required    bool      `json:"required"`
	Error       string    `json:"error,omitempty"`
}

type fieldType struct {
	Kind    string      `json:"kind"`
	Entries []enumEntry `json:"entries"`
}

type enumEntry struct {
	Value       string `json:"value"`
	Description string `json:"description"`
}

type formAnswer struct {
	ID    string `json:"id"`
	Value any    `json:"value"`
}

// form is a prompted command with its question worked out.
type form struct {
	params commandParams
	path   string
	r      *refactoring
	field  formField
	picked *choice // by the answer, if it is one of the entries
}

// formOf checks that the text is that of the offer, asks for the choices and
// reads the answer. It releases snap.
func (s *server) formOf(ctx context.Context, snap *navigation.Snapshot, params commandParams) (*form, error) {
	invalid := func(format string, args ...any) error {
		return rpcError{Code: codeInvalidParams, Message: fmt.Sprintf(format, args...)}
	}

	if !s.prompts || len(params.Arguments) != 1 {
		return nil, invalid("%s takes one argument, from a client that can be asked", params.Command)
	}

	var offered offer

	err := json.Unmarshal(params.Arguments[0], &offered)
	if err != nil {
		return nil, invalid("%v", err)
	}

	path, content, err := editable(snap, offered.URI)
	if err != nil {
		return nil, err
	}

	moved := rpcError{Code: codeContentModified, Message: "the text changed since the action was offered"}
	if hashOf(content) != offered.Hash {
		return nil, moved
	}

	at, ok, err := s.selection(ctx, snap, path, content, offered.Range)
	if err != nil {
		return nil, err
	}

	var r *refactoring

	i := slices.IndexFunc(refactorings, func(a refactorAction) bool { return a.kind == promptedKinds[params.Command] })
	if ok {
		r = refactorings[i].find(at)
	}

	if r == nil {
		return nil, moved
	}

	req, err := refactoringRequest(snap, path, r.signature)
	if err != nil {
		return nil, err
	}

	snap.Release()

	var choices []choice

	err = s.planning(ctx, req, path, func(engine *refactor.DefaultEngine, ws *types.Workspace) error {
		choices, err = r.asks.choices(engine, ws)
		if err != nil {
			return planRefused(req.root, err)
		}

		return nil
	})

	err = s.settled(epochOf(ctx), err)
	if err != nil {
		return nil, err
	}

	if len(choices) == 0 {
		return nil, refused(errors.New(r.asks.none))
	}

	f := &form{params: params, path: path, r: r, field: formField{
		ID: r.asks.id, Description: r.asks.text, Required: true, Type: fieldType{Kind: "enum"},
	}}

	for _, c := range choices {
		f.field.Type.Entries = append(f.field.Type.Entries, enumEntry{Value: c.value, Description: c.value})
	}

	// The answers are the client's word.
	var value string

	for n, a := range params.FormAnswers {
		text, isString := a.Value.(string)
		if a.ID != f.field.ID || n > 0 || !isString {
			return nil, invalid("%s is answered once, by the string %q", params.Command, f.field.ID)
		}

		value = text
	}

	if len(params.FormAnswers) == 0 {
		return f, nil
	}

	i = slices.IndexFunc(choices, func(c choice) bool { return c.value == value })
	if i < 0 {
		f.field.Error = strconv.Quote(value) + " is not one of the entries"
		return f, nil
	}

	f.picked = &choices[i]

	return f, nil
}

// picked returns the edit of what was picked in f.
func (s *server) picked(ctx context.Context, f *form) (*workspaceEdit, error) {
	snap, err := s.nav.Snapshot()
	if err != nil {
		return nil, err
	}
	defer snap.Release()

	return s.refactorEdit(ctx, snap, f.path, &refactoring{
		title: f.r.title, signature: f.r.signature, prepare: planned(f.picked.plan),
	})
}

// resolveCommand asks what a command needs, until it has an answer that plans.
func (s *server) resolveCommand(ctx context.Context, snap *navigation.Snapshot, params json.RawMessage) (any, error) {
	var p commandParams

	err := json.Unmarshal(params, &p)
	if err != nil {
		return nil, rpcError{Code: codeInvalidParams, Message: err.Error()}
	}

	if promptedKinds[p.Command] == "" {
		return p, nil // the command asks nothing
	}

	f, err := s.formOf(ctx, snap, p)
	if err != nil {
		return nil, err
	}

	if f.picked != nil {
		// Planned here too, so that the reason is shown where another can be picked.
		_, err = s.picked(ctx, f)

		refusal, isRefusal := errors.AsType[rpcError](err)

		switch {
		case isRefusal && refusal.Code == codeRequestFailed:
			f.field.Error = refusal.Message
		case err != nil:
			return nil, err
		default:
			return promptedParams{commandParams: p}, nil
		}
	}

	return promptedParams{commandParams: p, FormFields: []formField{f.field}}, nil
}

// executePrompted runs a prompted command with its answer: the client is asked
// to apply what was planned.
func (s *server) executePrompted(ctx context.Context, snap *navigation.Snapshot, params json.RawMessage) (any, error) {
	var p commandParams

	err := json.Unmarshal(params, &p)
	if err != nil {
		return nil, rpcError{Code: codeInvalidParams, Message: err.Error()}
	}

	title := p.Command

	err = func() error {
		f, err := s.formOf(ctx, snap, p)
		if err != nil {
			return err
		}

		title = f.r.title

		if f.picked == nil {
			reason := f.field.Error
			if reason == "" {
				reason = "there is no answer to " + f.field.ID + ": resolve the command first"
			}

			return rpcError{Code: codeInvalidParams, Message: reason}
		}

		edit, err := s.picked(ctx, f)
		if err != nil {
			return err
		}

		// A cancelled command changes nothing.
		err = ctx.Err()
		if err != nil {
			return err
		}

		return s.applyEdit(title, edit)
	}()
	if err == nil || ctx.Err() != nil {
		return nil, err
	}

	code := codeRequestFailed

	reply, ok := errors.AsType[rpcError](err)
	if ok {
		code = reply.Code
	}

	return nil, s.commandFailed(title, code, err)
}

// applyEdit asks the client to apply edit, and fails when it says it did not.
func (s *server) applyEdit(label string, edit *workspaceEdit) error {
	var reply struct {
		Applied       bool   `json:"applied"`
		FailureReason string `json:"failureReason"`
	}

	err := s.ask("workspace/applyEdit", map[string]any{"label": label, "edit": edit})(&reply)
	if err != nil {
		return fmt.Errorf("apply: %w", err)
	}

	if !reply.Applied {
		return fmt.Errorf("the editor did not apply the change: %s", reply.FailureReason)
	}

	return nil
}

// moveSymbol offers to move the package-level declaration named at the
// selection to another package of its module.
func moveSymbol(at *selected) *refactoring {
	if !at.prompts || strings.HasSuffix(at.path, "_test.go") || at.imports("C") || at.linksNames() {
		return nil
	}

	name, decl, ok := at.declaredName()
	if !ok || embeds(decl) {
		return nil
	}

	if fn, is := decl.(*ast.FuncDecl); is && (fn.Recv != nil || at.runByGo(fn)) {
		return nil
	}

	symbol := name.Name

	return &refactoring{
		title:     "Move " + symbol + " to another package…",
		signature: &navigation.Target{Name: symbol, Declared: navigation.Location{Path: at.path}},
		asks: &question{
			command: moveSymbolCommand, id: "package", text: "Package to move " + symbol + " to",
			none: "no other package of the module can take " + symbol,
			choices: func(engine *refactor.DefaultEngine, ws *types.Workspace) ([]choice, error) {
				from := filepath.Dir(at.path)

				moved, targets, err := engine.MoveTargets(ws, from, symbol)
				if err != nil {
					return nil, err
				}

				var out []choice

				for _, to := range targets {
					out = append(out, choice{analysis.ComputeImportPath(ws, to), movePlan(at.path, symbol, to, moved)})
				}

				return out, nil
			},
		},
	}
}

// movePlan moves symbol of the file at path, and what is in moved with it, to
// the package in the folder to.
func movePlan(path, symbol, to string, moved []string) planner {
	return func(engine *refactor.DefaultEngine, ws *types.Workspace) (*types.RefactoringPlan, error) {
		why, err := engine.InitOrderObstacle(ws, path, moved)
		if err != nil {
			return nil, err
		}

		if why != "" {
			return nil, fmt.Errorf("cannot move %s: %s, and packages are initialized before those that import them", symbol, why)
		}

		// The files a move writes to are built everywhere.
		if file := engine.ConstrainedDeclaration(ws, filepath.Dir(path), moved); file != "" {
			return nil, fmt.Errorf("cannot move %s: %s has a build constraint that the file it moves to would not have",
				symbol, filepath.Base(file))
		}

		set := engine.WorkspaceSet()

		// A broken file may use what moves along, too.
		for _, name := range moved {
			target := &navigation.Target{Name: name, Declared: navigation.Location{Path: path}}

			err := checkSyntaxErrors(set, &renameRequest{target: target})
			if err != nil {
				return nil, err
			}
		}

		plan, err := engine.MoveSymbolAcrossConfigs(types.MoveSymbolRequest{
			SymbolName: symbol, FromPackage: filepath.Dir(path), ToPackage: to,
		})
		if err != nil {
			return nil, err
		}

		return plan, blankImported(set, plan)
	}
}

// blankImported refuses a plan that deletes the last file of a package that is
// imported for its effects.
func blankImported(set *analysis.WorkspaceSet, plan *types.RefactoringPlan) error {
	ws := set.Primary().Workspace

	deleted := make(map[string]bool)

	for _, c := range plan.Changes {
		if c.Delete {
			deleted[c.File] = true
		}
	}

	for gone := range deleted {
		dir := filepath.Dir(gone)

		pkg := ws.Packages[dir]
		if pkg == nil || strings.HasSuffix(gone, "_test.go") {
			continue
		}

		left := false
		for _, f := range pkg.Files {
			left = left || !deleted[f.Path]
		}

		if left {
			continue
		}

		imported := strconv.Quote(analysis.ComputeImportPath(ws, dir))

		for _, other := range set.Sources().Dirs() {
			for _, f := range set.Sources().Dir(other) {
				if f.AST == nil {
					continue
				}

				for _, spec := range f.AST.Imports {
					if spec.Path.Value == imported && spec.Name != nil && spec.Name.Name == "_" {
						return fmt.Errorf("%s:%d imports %s for its effects, and the move would delete %s, its last file",
							f.Path, lineOf(f.Content, spec.Pos()-f.AST.FileStart), imported, gone)
					}
				}
			}
		}
	}

	return nil
}

// lineOf returns the line of the byte at offset.
func lineOf(content []byte, offset token.Pos) int {
	return strings.Count(string(content[:offset]), "\n") + 1
}

// implementInterface offers to declare the methods that the type named at the
// selection lacks of an interface.
func implementInterface(at *selected) *refactoring {
	if !at.prompts || strings.HasSuffix(at.path, "_test.go") {
		return nil
	}

	name, decl, ok := at.declaredName()
	if !ok {
		return nil
	}

	group, ok := decl.(*ast.GenDecl)
	if !ok || group.Tok != token.TYPE {
		return nil
	}

	for _, spec := range group.Specs {
		t := spec.(*ast.TypeSpec)
		if _, isInterface := t.Type.(*ast.InterfaceType); t.Name == name && (isInterface || t.Assign.IsValid()) {
			return nil
		}
	}

	typeName, dir := name.Name, filepath.Dir(at.path)

	return &refactoring{title: "Implement an interface…", asks: &question{
		command: implementInterfaceCommand, id: "interface", text: "Interface for " + typeName + " to implement",
		none: typeName + " lacks no method of any interface that is found",
		choices: func(engine *refactor.DefaultEngine, ws *types.Workspace) ([]choice, error) {
			found, err := engine.InterfacesToImplement(ws, dir, typeName)
			if err != nil {
				return nil, err
			}

			var out []choice

			for _, i := range found {
				request := refactor.ImplementInterfaceRequest{Type: typeName, Package: dir, Interface: i.Name, InterfacePackage: i.Package}
				value := strings.TrimPrefix(i.Package+"."+i.Name, ".")

				out = append(out, choice{value, func(engine *refactor.DefaultEngine, ws *types.Workspace) (*types.RefactoringPlan, error) {
					return engine.ImplementInterface(ws, request)
				}})
			}

			return out, nil
		},
	}}
}
