package lsp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"

	"github.com/mamaar/gorefactor/pkg/analysis"
)

const (
	tidyKind = "source.tidy"

	tidyCommand           = "gorefactor.tidy"
	addRequirementCommand = "gorefactor.addRequirement"

	executeCommandMethod = "workspace/executeCommand"
)

type command struct {
	Title     string `json:"title"`
	Command   string `json:"command"`
	Arguments []any  `json:"arguments"`
}

// requirementArguments is what the commands are given.
type requirementArguments struct {
	URI     string `json:"uri"`               // of the go.mod
	Package string `json:"package,omitempty"` // to require the module of
}

// advertiseCommands adds what a client that applies edits is offered.
func advertiseCommands(capabilities map[string]any) {
	capabilities["codeActionProvider"] = map[string]any{"codeActionKinds": []string{quickFix, sourceFixAll, organizeImports, tidyKind}}
	capabilities["executeCommandProvider"] = map[string]any{"commands": []string{tidyCommand, addRequirementCommand}}
}

// commandAction is an action that runs name, which only the user's pick does.
func commandAction(title, kind, name string, arguments requirementArguments) codeAction {
	return codeAction{Title: title, Kind: kind, Command: &command{Title: title, Command: name, Arguments: []any{arguments}}}
}

func addRequirementAction(mod, pkg string) codeAction {
	arguments := requirementArguments{URI: uriOf(mod), Package: pkg}

	return commandAction("Add "+pkg+" to go.mod", quickFix, addRequirementCommand, arguments)
}

type codeActionParams struct {
	Range   span `json:"range"`
	Context struct {
		Only []string `json:"only"`
	} `json:"context"`
}

// moduleCodeAction offers to tidy a go.mod, and to add the requirements it lacks.
func (s *server) moduleCodeAction(ctx context.Context, doc moduleDocument, params json.RawMessage) (any, error) {
	var p codeActionParams

	err := json.Unmarshal(params, &p)
	if err != nil {
		return nil, rpcError{Code: codeInvalidParams, Message: err.Error()}
	}

	actions := []codeAction{}

	if !s.appliesEdits || filepath.Base(doc.path) != modName {
		return actions, nil
	}

	if wanted(p.Context.Only, quickFix) {
		found, err := s.problemsOf(ctx, doc)
		if err != nil {
			return nil, err
		}

		for _, problem := range found {
			d := s.problemDiagnostic(doc.content, problem)
			if problem.missing == "" || d.Range.Start.Line > p.Range.End.Line || d.Range.End.Line < p.Range.Start.Line {
				continue
			}

			a := addRequirementAction(doc.path, problem.missing)
			a.Diagnostics = []diagnostic{d}
			actions = append(actions, a)
		}
	}

	if wanted(p.Context.Only, tidyKind) {
		actions = append(actions, commandAction("Run go mod tidy", tidyKind, tidyCommand, requirementArguments{URI: uriOf(doc.path)}))
	}

	return actions, nil
}

// requireActions offers to add the requirement for each import of the Go file at
// path, on the lines of at, that no module provides.
func (s *server) requireActions(path string, content []byte, at span, only []string) ([]codeAction, error) {
	if !s.appliesEdits || !wanted(only, quickFix) {
		return nil, nil
	}

	// Editors ask at every move of the cursor, mostly away from the imports.
	imports := importsOn(path, content, at)
	mod := analysis.GoModFile(filepath.Dir(path))

	if len(imports) == 0 || mod == "" {
		return nil, nil
	}

	text, _, _, err := s.moduleDocs.text(mod)
	if err != nil {
		return nil, err
	}

	required, err := modfile.ParseLax(mod, text, nil)
	if err != nil {
		return nil, nil //nolint:nilerr // the errors are of that file
	}

	siblings, err := s.siblings(filepath.Dir(mod))
	if err != nil {
		return nil, err
	}

	var actions []codeAction

	for _, imported := range imports {
		if !provides(imported, required, siblings) {
			actions = append(actions, addRequirementAction(mod, imported))
		}
	}

	return actions, nil
}

// importsOn returns the imports of the Go file on the lines of at.
func importsOn(path string, content []byte, at span) []string {
	files := token.NewFileSet()

	// What parses of a file with errors still has its imports.
	file, _ := parser.ParseFile(files, path, content, parser.ImportsOnly)
	if file == nil {
		return nil
	}

	var out []string

	for _, spec := range file.Imports {
		line := files.Position(spec.Pos()).Line - 1

		imported, err := strconv.Unquote(spec.Path.Value)
		if err == nil && module.CheckImportPath(imported) == nil && line >= at.Start.Line && line <= at.End.Line {
			out = append(out, imported)
		}
	}

	return out
}

// executeCommand runs what the user picked: it may use the network. The server
// writes no file: the client is asked to apply the changes.
func (s *server) executeCommand(ctx context.Context, params json.RawMessage) (any, error) {
	var p struct {
		Command   string                 `json:"command"`
		Arguments []requirementArguments `json:"arguments"`
	}

	err := json.Unmarshal(params, &p)
	if err != nil {
		return nil, rpcError{Code: codeInvalidParams, Message: err.Error()}
	}

	if len(p.Arguments) != 1 {
		return nil, rpcError{Code: codeInvalidParams, Message: p.Command + " takes one argument"}
	}

	mod, err := pathOf(p.Arguments[0].URI)
	if err != nil || filepath.Base(mod) != modName {
		return nil, rpcError{Code: codeInvalidParams, Message: "not a go.mod: " + p.Arguments[0].URI}
	}

	var change modChange

	switch pkg := p.Arguments[0].Package; p.Command {
	case tidyCommand:
		change = modChange{title: "go mod tidy", verb: []string{"mod", "tidy"}}
	case addRequirementCommand:
		// Which also keeps it from passing for a flag.
		err := module.CheckImportPath(pkg)
		if err != nil {
			return nil, rpcError{Code: codeInvalidParams, Message: err.Error()}
		}

		change = modChange{title: "go get " + pkg, verb: []string{"get"}, args: []string{pkg}, imported: pkg}
	default:
		return nil, rpcError{Code: codeInvalidParams, Message: "unknown command " + p.Command}
	}

	err = s.changeModule(ctx, mod, change)
	if err == nil || ctx.Err() != nil {
		return nil, err
	}

	message := change.title + ": " + err.Error()

	const errorMessage = 1 // MessageType

	s.notify("window/showMessage", map[string]any{"type": errorMessage, "message": message})

	return nil, rpcError{Code: codeRequestFailed, Message: message}
}

// modChange is a go command that changes go.mod and go.sum.
type modChange struct {
	title    string
	verb     []string
	args     []string
	imported string // the package whose module is added
}

// moduleText is a module file as it was when a command started.
type moduleText struct {
	path    string
	content []byte // nil when there is no file
	version int
	open    bool
}

func (s *server) moduleText(path string) (moduleText, error) {
	content, version, open, err := s.moduleDocs.text(path)

	return moduleText{path: path, content: content, version: version, open: open}, err
}

// changeModule runs change on copies of the module files of the go.mod at mod,
// and asks the client to make them what the copies became.
func (s *server) changeModule(ctx context.Context, mod string, change modChange) error {
	before := make([]moduleText, 2)

	for i, path := range []string{mod, filepath.Join(filepath.Dir(mod), "go.sum")} {
		var err error

		before[i], err = s.moduleText(path)
		if err != nil {
			return err
		}
	}

	env := []string{"GOFLAGS=" + os.Getenv("GOFLAGS") + " -mod=mod"}

	c, err := copyModule(filepath.Dir(mod), before[0].content, before[1].content, s.nav.Unsaved(), env)
	if err != nil {
		return err
	}
	defer c.remove()

	_, err = c.run(ctx, change.verb, change.args...)
	if err != nil {
		return err
	}

	after := make([][]byte, len(before))

	for i, b := range before {
		after[i], _, _, err = s.moduleDocs.text(filepath.Join(c.dir, filepath.Base(b.path)))
		if err != nil {
			return err
		}
	}

	if change.imported != "" {
		after[0], err = direct(after[0], change.imported)
		if err != nil {
			return err
		}
	}

	for _, b := range before {
		now, err := s.moduleText(b.path)
		if err != nil {
			return err
		}

		if string(now.content) != string(b.content) {
			return errors.New(b.path + " changed meanwhile")
		}
	}

	return s.applyModuleFiles(change.title, before, after)
}

// direct marks the requirement that provides the package at imported, which the
// module imports, as a direct one. go get does not.
func direct(content []byte, imported string) ([]byte, error) {
	file, err := modfile.Parse(modName, content, nil)
	if err != nil {
		return nil, fmt.Errorf("read what go get wrote: %w", err)
	}

	required, ok := requirementOf(imported, file)
	if !ok || !required.Indirect {
		return content, nil
	}

	required.Indirect = false

	file.SetRequireSeparateIndirect(file.Require)
	file.Cleanup()

	return modfile.Format(file.Syntax), nil
}

// applyModuleFiles asks the client to change the files of before into after.
func (s *server) applyModuleFiles(label string, before []moduleText, after [][]byte) error {
	files := make(map[string][]textEdit)
	versions := make(map[string]int)

	var created []any

	for i, b := range before {
		if string(b.content) == string(after[i]) {
			continue
		}

		if b.content == nil {
			if !s.createsFiles || !s.documentChanges {
				return fmt.Errorf("%s does not exist and this editor cannot create files: create it empty, then try again", b.path)
			}

			created = append(created, map[string]any{"kind": "create", "uri": uriOf(b.path)})
		}

		files[b.path] = s.lineEdits(b.content, string(after[i]))

		if b.open {
			versions[b.path] = b.version
		}
	}

	if len(files) == 0 {
		return nil
	}

	var edit any = s.editOfFiles(files, versions)

	if len(created) > 0 {
		for _, d := range s.editOfFiles(files, versions).DocumentChanges {
			created = append(created, d)
		}

		edit = map[string]any{"documentChanges": created}
	}

	// The client says in its reply whether it did, and tells the user if not.
	err := s.ask("workspace/applyEdit", map[string]any{"label": label, "edit": edit})()
	if err != nil {
		return fmt.Errorf("apply: %w", err)
	}

	return nil
}
