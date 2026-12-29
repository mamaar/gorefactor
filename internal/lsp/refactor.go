package lsp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/format"
	"go/token"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/navigation"
	"github.com/mamaar/gorefactor/pkg/refactor"
	"github.com/mamaar/gorefactor/pkg/types"
)

// planner plans a refactoring on a strict engine. ws is the view that has the
// file the action was asked for.
type planner func(engine *refactor.DefaultEngine, ws *types.Workspace) (*types.RefactoringPlan, error)

// refactoring is what an action would do at a selection.
type refactoring struct {
	title string
	// prepare asks snap for what the planner needs and returns it.
	prepare func(ctx context.Context, snap *navigation.Snapshot) (planner, error)
	// signature is the function whose callers, also in other modules, change.
	signature *navigation.Target
	// repairs are the compile errors the action is a fix of.
	repairs []navigation.Diagnostic
	// disabled says why the action cannot be run; prepare is then nil.
	disabled string
	// asks is what the action is prompted for; prepare is then nil.
	asks *question
}

// refactorAction is one kind of code action. find tells cheaply, mostly from the
// syntax, whether there is something at the selection for it to do.
type refactorAction struct {
	kind string
	find func(at *selected) *refactoring
}

// actionData is what codeAction/resolve needs to plan an action again.
type actionData struct {
	Kind    string `json:"kind"`
	URI     string `json:"uri"`
	Range   span   `json:"range"`
	Version int    `json:"version"`
}

// refactorActions offers the refactorings at the range. A client that resolves
// actions gets their edits then; another only for the kinds it asks for, and
// only those that the planners accept.
func (s *server) refactorActions(
	ctx context.Context, snap *navigation.Snapshot, uri, path string, content []byte, within span, only []string,
) ([]codeAction, error) {
	var offered []refactorAction

	for _, a := range refactorings {
		// Unasked, a client that cannot resolve gets the repairs alone: the
		// others would be planned at every move. Prompted ones are planned
		// when they are run.
		unasked := !s.resolvesActions && len(only) == 0 && !strings.HasPrefix(a.kind, quickFix+".")
		if wanted(only, a.kind) && (!unasked || isPrompted(a.kind)) {
			offered = append(offered, a)
		}
	}

	if len(offered) == 0 {
		return nil, nil
	}

	at, ok, err := s.selection(ctx, snap, path, content, within)
	if err != nil || !ok {
		return nil, err
	}

	var actions []codeAction

	found := make(map[string]*refactoring)
	version := s.diagnosis.versions()[path]

	for _, a := range offered {
		r := a.find(at)
		if r == nil {
			continue
		}

		if r.disabled != "" {
			if s.disablesActions {
				actions = append(actions, codeAction{Title: r.title, Kind: a.kind, Disabled: &disabled{Reason: r.disabled}})
			}

			continue
		}

		if r.asks != nil {
			actions = append(actions, promptedAction(a.kind, r, uri, within, content))
			continue
		}

		action := codeAction{
			Title: r.title, Kind: a.kind, Data: &actionData{Kind: a.kind, URI: uri, Range: within, Version: version},
		}
		if len(r.repairs) > 0 {
			action.Diagnostics = s.converted(snap, content, r.repairs)
		}

		actions = append(actions, action)
		found[a.kind] = r
	}

	if s.resolvesActions || len(actions) == 0 {
		return actions, nil
	}

	// Each plan gives up its snapshot, so it takes one of its own, which this one must not be in the way of.
	snap.Release()

	planned := actions[:0]

	for _, a := range actions {
		if a.Disabled != nil || a.Command != nil {
			planned = append(planned, a)
			continue
		}

		fresh, err := s.nav.Snapshot()
		if err != nil {
			return nil, err
		}

		edit, err := s.refactorEdit(ctx, fresh, path, found[a.Kind])
		fresh.Release()

		refusal, isRefusal := errors.AsType[rpcError](err)

		switch {
		case isRefusal && refusal.Code == codeRequestFailed:
			s.logger.Debug("action not offered", "file", path, "action", a.Title, "reason", refusal.Message)
		case err != nil:
			return nil, err
		default:
			a.Edit, a.Data = edit, nil
			planned = append(planned, a)
		}
	}

	if epochOf(ctx).Err() != nil {
		return nil, rpcError{Code: codeContentModified, Message: "the text changed while planning"}
	}

	return planned, nil
}

// resolveCodeAction fills in the edit of an action.
func (s *server) resolveCodeAction(ctx context.Context, snap *navigation.Snapshot, params json.RawMessage) (any, error) {
	var action codeAction

	err := json.Unmarshal(params, &action)
	if err != nil {
		return nil, rpcError{Code: codeInvalidParams, Message: err.Error()}
	}

	data := action.Data
	if data == nil {
		return action, nil
	}

	path, content, err := editable(snap, data.URI)
	if err != nil {
		return nil, err
	}

	moved := rpcError{Code: codeContentModified, Message: "the text changed since the action was offered"}
	if s.diagnosis.versions()[path] != data.Version {
		return nil, moved
	}

	i := slices.IndexFunc(refactorings, func(a refactorAction) bool { return a.kind == data.Kind })
	if i < 0 {
		return nil, rpcError{Code: codeInvalidParams, Message: "unknown action " + data.Kind}
	}

	at, ok, err := s.selection(ctx, snap, path, content, data.Range)
	if err != nil {
		return nil, err
	}

	var r *refactoring
	if ok {
		r = refactorings[i].find(at)
	}

	if r == nil || r.disabled != "" {
		return nil, moved
	}

	action.Edit, err = s.refactorEdit(ctx, snap, path, r)
	if err != nil {
		return nil, err
	}

	return action, nil
}

// refactorEdit plans r, asked for in the file at path, and returns its edit.
// It releases snap before planning.
func (s *server) refactorEdit(
	ctx context.Context, snap *navigation.Snapshot, path string, r *refactoring,
) (*workspaceEdit, error) {
	plan, err := r.prepare(ctx, snap)
	if err != nil {
		return nil, refused(err)
	}

	req, err := refactoringRequest(snap, path, r.signature)
	if err != nil {
		return nil, err
	}

	versions := s.diagnosis.versions()

	snap.Release()

	files, generated, err := s.planRefactoring(ctx, req, path, plan)

	err = s.settled(epochOf(ctx), err)
	if err != nil {
		return nil, err
	}

	s.warnOfGenerated(req.root, "refactoring", generated)

	return s.operationsEditOf(files, versions)
}

// refactoringRequest is what planning from the file at path needs: the text of
// the open documents, and the modules that use signature.
func refactoringRequest(snap *navigation.Snapshot, path string, signature *navigation.Target) (*renameRequest, error) {
	roots := snap.ModuleRoots()
	req := &renameRequest{target: signature, open: snap.Overlay(), root: rootOf(roots, path)}
	req.dirs = []string{req.root}

	if req.root == "" {
		return nil, refused(errors.New("the file is in no module of the workspace"))
	}

	if signature != nil {
		linked, err := analysis.LinkedModules(roots, req.root)

		switch {
		case err == nil:
			req.dirs = linked
		case token.IsExported(signature.Name):
			return nil, refused(err)
		}
	}

	return req, nil
}

// operationsEditOf renders files, creating those that are new and renaming
// those that move before any edit, and deleting those left empty after all of
// them.
func (s *server) operationsEditOf(files []fileEdit, versions map[string]int) (*workspaceEdit, error) {
	edits := make(map[string][]textEdit, len(files))

	var created, renamed, deleted []documentEdit

	for _, f := range files {
		name := filepath.Base(f.path)

		if f.from != "" {
			if !s.renamesFiles || !s.documentChanges {
				return nil, refused(fmt.Errorf("%s would move and this editor cannot rename files", filepath.Base(f.from)))
			}

			renamed = append(renamed, documentEdit{Kind: "rename", OldURI: uriOf(f.from), NewURI: uriOf(f.path)})

			if version, ok := versions[f.from]; ok {
				versions[f.path] = version
			}

			if len(f.changes) == 0 {
				continue
			}
		}

		if f.deleted {
			if !s.deletesFiles || !s.documentChanges {
				return nil, refused(fmt.Errorf("%s would be left with nothing in it and this editor cannot delete files", name))
			}

			deleted = append(deleted, fileOperation("delete", f.path))

			continue
		}

		if f.created && (!s.createsFiles || !s.documentChanges) {
			return nil, refused(fmt.Errorf("%s does not exist and this editor cannot create files", name))
		}

		var err error

		if f.created {
			created = append(created, fileOperation("create", f.path))
			edits[f.path], err = s.newText(f)
		} else {
			edits[f.path], err = s.rewritten(f.content, f.changes)
		}

		if err != nil {
			return nil, err
		}
	}

	edit := s.editOfFiles(edits, versions)
	edit.DocumentChanges = slices.Concat(created, renamed, edit.DocumentChanges, deleted)

	return &edit, nil
}

// newText returns the edit that fills the new file of f: formatted, with its
// imports grouped and the line ends of what it was made of.
func (s *server) newText(f fileEdit) ([]textEdit, error) {
	after, err := refactor.NewSerializer().ApplyChangesToContent(nil, f.changes)
	if err != nil {
		return nil, err
	}

	after, err = format.Source(after)
	if err != nil {
		return nil, fmt.Errorf("format %s: %w", f.path, err)
	}

	after, err = grouped(f.path, nil, after)
	if err != nil {
		return nil, err
	}

	return s.lineEdits(nil, string(refactor.LineEnded([]byte(f.changes[0].NewText), after))), nil
}

// planRefactoring runs plan and returns its changes per file, and the
// generated files among those.
func (s *server) planRefactoring(
	ctx context.Context, req *renameRequest, path string, plan planner,
) ([]fileEdit, []string, error) {
	var (
		files     []fileEdit
		generated []string
	)

	err := s.planning(ctx, req, path, func(engine *refactor.DefaultEngine, ws *types.Workspace) error {
		planned, err := plan(engine, ws)
		if err != nil {
			return planRefused(req.root, err)
		}

		err = checkPlan(req.root, planned)
		if err != nil {
			return planRefused(req.root, err)
		}

		set := engine.WorkspaceSet()

		files, err = editsOf(set, planned)
		if err != nil {
			return err
		}

		err = outdated(set, req, files)
		if err != nil {
			return err
		}

		for _, f := range files {
			if refactor.IsGeneratedSource(f.path, f.content) {
				generated = append(generated, f.path)
			}
		}

		return nil
	})
	if err != nil {
		return nil, nil, err
	}

	return files, generated, nil
}

// planning runs f on an engine that has what req needs, with the view that
// builds the file at path. No other planning runs meanwhile.
func (s *server) planning(
	ctx context.Context, req *renameRequest, path string,
	f func(engine *refactor.DefaultEngine, ws *types.Workspace) error,
) error {
	r := s.refactorer

	r.mu.Lock()
	defer r.mu.Unlock()

	err := ctx.Err()
	if err != nil {
		return err
	}

	r.sync(req.open)

	engine := r.holding(req.dirs)
	if engine == nil {
		engine, err = r.engine(req.dirs, s.nav.Loading)
		if err != nil {
			return refused(err)
		}
	}

	set := engine.WorkspaceSet()

	if req.target != nil {
		err := checkSyntaxErrors(set, req)
		if err != nil {
			return err
		}
	}

	ws, err := workspaceWith(set, path)
	if err != nil {
		return refused(err)
	}

	return f(engine, ws)
}

// planRefused is refused for a planner's error: the reason and the first place
// that stops it on one line, without the layers it passed.
func planRefused(root string, err error) error {
	var reason rpcError

	if !errors.As(refused(err), &reason) {
		return err
	}

	message := reason.Message

	for _, layer := range []string{"execute: ", "validation failed: "} {
		_, after, ok := strings.Cut(message, layer)
		if ok {
			message = after
		}
	}

	message = strings.ReplaceAll(message, root+string(filepath.Separator), "")
	reason.Message = strings.Replace(strings.Replace(message, ":\n  ", ": ", 1), ":\n", ": ", 1)

	return reason
}

// checkPlan refuses a plan that the MCP tools would show as blocked, or that
// leaves a place as it is.
func checkPlan(root string, plan *types.RefactoringPlan) error {
	if plan.Impact != nil {
		for _, issue := range plan.Impact.PotentialIssues {
			if issue.Severity == types.Error {
				return errors.New(issue.Description)
			}
		}
	}

	if len(plan.SkippedSites) > 0 {
		site := plan.SkippedSites[0]

		file, err := filepath.Rel(root, site.File)
		if err != nil {
			file = site.File
		}

		return fmt.Errorf("%s:%d cannot be rewritten: %s", file, site.Line, site.Reason)
	}

	if len(plan.Changes) == 0 {
		return errors.New("there is nothing to change here")
	}

	return nil
}

// workspaceWith returns the view of set that builds the file at path.
func workspaceWith(set *analysis.WorkspaceSet, path string) (*types.Workspace, error) {
	ws := set.Primary().Workspace

	_, _, err := ws.FindFile(path)
	if err == nil {
		return ws, nil
	}

	views, err := set.Views()
	if err != nil {
		return nil, fmt.Errorf("load the build configurations: %w", err)
	}

	for _, v := range views {
		_, _, err := v.Workspace.FindFile(path)
		if err == nil {
			return v.Workspace, nil
		}
	}

	return nil, fmt.Errorf("no build configuration compiles %s", filepath.Base(path))
}

// unusedName returns base, or base with the first number that no file of the
// package in dir writes as a name.
func unusedName(set *analysis.WorkspaceSet, dir, base string) string {
	name := base

	for n := 1; ; n++ {
		used := slices.ContainsFunc(set.Sources().Dir(dir), func(f *analysis.SourceFile) bool {
			return namesIdentifier(f.Content, name)
		})
		if !used && !token.IsKeyword(name) {
			return name
		}

		name = base + strconv.Itoa(n)
	}
}

// holding returns a loaded engine that has the modules at dirs. r.mu must be held.
func (r *refactorer) holding(dirs []string) *refactor.DefaultEngine {
	for _, key := range slices.Sorted(maps.Keys(r.engines)) {
		p := r.engines[key]
		if !slices.ContainsFunc(dirs, func(dir string) bool { return !slices.Contains(p.dirs, dir) }) {
			return p.engine
		}
	}

	return nil
}

// rewritten returns the edits that make changes to content. A file that gofmt
// left as it is stays formatted, and one with CRLF line ends keeps them.
func (s *server) rewritten(content []byte, changes []types.Change) ([]textEdit, error) {
	after, err := refactor.NewSerializer().ApplyChangesToContent(content, changes)
	if err != nil {
		return nil, err
	}

	if keptByGofmt(content) {
		after, err = format.Source(after)
		if err != nil {
			return nil, err
		}
	}

	return s.lineEdits(content, string(after)), nil
}
