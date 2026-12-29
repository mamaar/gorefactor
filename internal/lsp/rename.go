package lsp

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/parser"
	"go/scanner"
	"go/token"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/fsnotify/fsnotify"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/navigation"
	"github.com/mamaar/gorefactor/pkg/refactor"
	"github.com/mamaar/gorefactor/pkg/types"
	"github.com/mamaar/gorefactor/pkg/watch"
)

// refactorer holds the workspaces refactorings are planned in: strict ones,
// apart from the navigator's, with their own copy of the unsaved text, so that
// planning does not hold up edits.
type refactorer struct {
	logger *slog.Logger

	mu      sync.Mutex // held while planning
	overlay analysis.Overlay
	engines map[string]*planning // by the module folders they loaded

	diskMu sync.Mutex
	disk   map[string]bool // paths changed on disk that the engines lack
}

// planning is an engine and the module folders it loaded.
type planning struct {
	dirs   []string
	engine *refactor.DefaultEngine
}

func newRefactorer(logger *slog.Logger) *refactorer {
	return &refactorer{
		logger: logger, overlay: make(analysis.Overlay),
		engines: make(map[string]*planning), disk: make(map[string]bool),
	}
}

// changed notes paths that changed on disk. It does not wait for planning.
func (r *refactorer) changed(paths ...string) {
	r.diskMu.Lock()
	defer r.diskMu.Unlock()

	for _, path := range paths {
		r.disk[path] = true
	}
}

// sync brings the engines up to date with disk and the unsaved text of open.
// r.mu must be held.
func (r *refactorer) sync(open analysis.Overlay) {
	r.diskMu.Lock()
	paths := slices.Collect(maps.Keys(r.disk))
	clear(r.disk)
	r.diskMu.Unlock()

	for path, text := range open {
		before, ok := r.overlay[path]
		if !ok || !bytes.Equal(before, text) {
			paths = append(paths, path)
		}
	}

	for path := range r.overlay {
		if _, ok := open[path]; !ok {
			paths = append(paths, path)
		}
	}

	clear(r.overlay)
	maps.Copy(r.overlay, open)
	slices.Sort(paths)
	paths = slices.Compact(paths)

	for key, p := range r.engines {
		set := p.engine.WorkspaceSet()

		var events []watch.ChangeEvent

		for _, path := range paths {
			loaded := p.holds(path)

			switch {
			// A module file or a folder, or a package the set does not follow.
			case !strings.HasSuffix(path, ".go"), !loaded && set.DependsOn(filepath.Dir(path), ""):
				delete(r.engines, key)
			case loaded:
				events = append(events, watch.ChangeEvent{Path: path, Op: fsnotify.Write})
			}
		}

		if r.engines[key] != nil && len(events) > 0 {
			watch.NewUpdater(set, r.logger).HandleChanges(events)
		}
	}
}

// holds reports whether path is a file of the modules p loaded.
func (p *planning) holds(path string) bool {
	root := rootOf(p.dirs, path)
	mod := analysis.GoModFile(filepath.Dir(path))

	// Not one of a module nested below those loaded.
	return root != "" && (len(mod) == 0 || len(filepath.Dir(mod)) <= len(root))
}

// engine returns the engine of the modules at dirs, loading it on first use.
func (r *refactorer) engine(dirs []string, loading func() func()) (*refactor.DefaultEngine, error) {
	key := strings.Join(slices.Sorted(slices.Values(dirs)), "\x00")

	p := r.engines[key]
	if p != nil {
		return p.engine, nil
	}

	if loading != nil {
		defer loading()()
	}

	// One that holds any of these modules is in the way of this one.
	maps.DeleteFunc(r.engines, func(_ string, p *planning) bool {
		return slices.ContainsFunc(p.dirs, func(dir string) bool { return slices.Contains(dirs, dir) })
	})

	engine := refactor.CreateEngineWithConfig(&refactor.EngineConfig{Overlay: r.overlay}, r.logger)

	err := engine.LoadModules(dirs)
	if err != nil {
		return nil, fmt.Errorf("load %s to rename in: %w", dirs[0], err)
	}

	r.engines[key] = &planning{dirs: dirs, engine: engine}

	return engine, nil
}

// rootOf returns the innermost of roots that holds path.
func rootOf(roots []string, path string) string {
	var found string

	for _, root := range roots {
		if strings.HasPrefix(path, root+string(filepath.Separator)) && len(root) > len(found) {
			found = root
		}
	}

	return found
}

type renameParams struct {
	TextDocument struct {
		URI string `json:"uri"`
	} `json:"textDocument"`
	Position position `json:"position"`
	NewName  string   `json:"newName"`
}

// refused is the reply to a rename that cannot be made; the first line of
// err's message says why, without the wrapping of the layers it passed.
func refused(err error) error {
	reason := err.Error()

	re, ok := errors.AsType[*types.RefactorError](err)
	if ok {
		reason = re.Message
	}

	return rpcError{Code: codeRequestFailed, Message: reason}
}

// renameable returns what a rename at p would rename.
func (s *server) renameable(ctx context.Context, snap *navigation.Snapshot, p renameParams) (*navigation.Target, error) {
	path, offset, err := s.place(snap, p.TextDocument.URI, p.Position)
	if err != nil {
		return nil, err
	}

	target, err := snap.Renameable(ctx, path, offset)
	if errors.Is(err, navigation.ErrNotRenameable) || errors.Is(err, navigation.ErrNotIncluded) {
		return nil, refused(err)
	}

	if err != nil {
		return nil, err
	}

	content, err := snap.ReadFile(target.Declared.Path)
	if err != nil {
		return nil, fmt.Errorf("read the declaration: %w", err)
	}

	if refactor.IsGeneratedSource(target.Declared.Path, content) {
		return nil, refused(fmt.Errorf("cannot rename %s: it is declared in a generated file", target.Name))
	}

	return target, nil
}

func (s *server) prepareRename(ctx context.Context, snap *navigation.Snapshot, params json.RawMessage) (any, error) {
	var p renameParams

	err := json.Unmarshal(params, &p)
	if err != nil {
		return nil, rpcError{Code: codeInvalidParams, Message: err.Error()}
	}

	at, found, err := s.signatureAt(snap, p)
	if err != nil {
		return nil, err
	}

	if found {
		return map[string]any{"range": at.span, "placeholder": at.Text}, nil
	}

	target, err := s.renameable(ctx, snap, p)
	if err != nil {
		return nil, err
	}

	content, err := snap.ReadFile(target.At.Path)
	if err != nil {
		return nil, fmt.Errorf("read the file asked about: %w", err)
	}

	return map[string]any{"range": s.span(content, target.At), "placeholder": target.Name}, nil
}

// renameRequest is one rename request, with what it takes from the snapshot.
type renameRequest struct {
	target  *navigation.Target
	newName string
	open    analysis.Overlay
	root    string   // of the module that declares the target
	dirs    []string // of the modules that may use it, root first
	// refs are the places that name the target, nil for a local.
	refs []navigation.Location
}

func (s *server) rename(ctx context.Context, snap *navigation.Snapshot, params json.RawMessage) (any, error) {
	var p renameParams

	err := json.Unmarshal(params, &p)
	if err != nil {
		return nil, rpcError{Code: codeInvalidParams, Message: err.Error()}
	}

	at, found, err := s.signatureAt(snap, p)
	if err != nil {
		return nil, err
	}

	if found {
		return s.editSignature(ctx, snap, at, p.NewName)
	}

	req, err := s.renamingOf(ctx, snap, p)
	if err != nil {
		return nil, err
	}

	versions := s.diagnosis.versions()

	snap.Release()

	files, generated, err := s.plan(ctx, req)

	err = s.settled(epochOf(ctx), err)
	if err != nil {
		return nil, err
	}

	s.warnOfGenerated(req.root, "rename", generated)

	if req.movesPackage() {
		return s.operationsEditOf(files, versions)
	}

	return s.workspaceEditOf(files, versions), nil
}

func (s *server) renamingOf(ctx context.Context, snap *navigation.Snapshot, p renameParams) (*renameRequest, error) {
	target, err := s.renameable(ctx, snap, p)
	if err != nil {
		return nil, err
	}

	req := &renameRequest{target: target, newName: p.NewName, open: snap.Overlay()}

	if !req.movesPackage() {
		err = refactor.CheckNewName(p.NewName)
		if err != nil {
			return nil, refused(err)
		}
	}

	if p.NewName == target.Name {
		return nil, refused(fmt.Errorf("%s is already the name", p.NewName))
	}

	req.root = rootOf(snap.ModuleRoots(), target.Declared.Path)

	private := target.Kind == navigation.LocalName || target.Kind != navigation.PackageName && !token.IsExported(target.Name)

	req.dirs, err = analysis.LinkedModules(snap.ModuleRoots(), req.root)
	if err != nil {
		if !private {
			return nil, refused(err)
		}

		// No other module can use it.
		req.dirs = []string{req.root}
	}

	if target.Kind == navigation.LocalName {
		return req, nil
	}

	at := target.Declared

	refs, err := snap.References(ctx, at.Path, at.Offset)
	if err != nil {
		return nil, fmt.Errorf("find the uses: %w", err)
	}

	req.refs = slices.Concat(refs.Declarations, refs.Uses)

	return req, nil
}

// movesPackage reports whether the new name, on a package clause, is a folder.
func (r *renameRequest) movesPackage() bool {
	t := r.target

	return t.Kind == navigation.PackageName && t.At == t.Declared && strings.Contains(r.newName, "/")
}

// checkStillExported refuses to unexport a name other packages write, which
// the planners would rewrite to what does not compile.
func checkStillExported(req *renameRequest, files []fileEdit) error {
	t := req.target
	if t.Kind == navigation.LocalName || t.Kind == navigation.PackageName ||
		!token.IsExported(t.Name) || token.IsExported(req.newName) {
		return nil
	}

	declaring, err := req.open.ReadFile(t.Declared.Path)
	if err != nil {
		return fmt.Errorf("read the declaration: %w", err)
	}

	// The package and its external tests share a folder.
	within := clauseName(declaring)

	for _, f := range files {
		if filepath.Dir(f.path) == t.Dir() && clauseName(f.content) == within {
			continue
		}

		use := navigation.Location{Path: f.path, Offset: f.changes[0].Start}

		return refused(fmt.Errorf("cannot rename %s to %s: %s has it in another package",
			t.Name, req.newName, placeIn(req.root, f.content, use)))
	}

	return nil
}

func clauseName(content []byte) string {
	file, err := parser.ParseFile(token.NewFileSet(), "", content, parser.PackageClauseOnly)
	if err != nil {
		return ""
	}

	return file.Name.Name
}

// placeIn formats l as file:line below root.
func placeIn(root string, content []byte, l navigation.Location) string {
	rel, err := filepath.Rel(root, l.Path)
	if err != nil {
		rel = l.Path
	}

	return rel + ":" + strconv.Itoa(1+bytes.Count(content[:l.Offset], []byte{'\n'}))
}

// fileEdit is the changes of one file, in the text they were planned from.
type fileEdit struct {
	path    string
	from    string // the file that moves to path, or ""
	created bool   // there is no file at path yet
	deleted bool   // nothing is left in the file
	content []byte
	changes []types.Change // by start
}

// staleError reports a file whose text is no longer the one a plan was made from.
type staleError struct{ path string }

func (e staleError) Error() string { return e.path + " changed on disk" }

// outdated returns a staleError for the first file that a plan or a use of the
// target is in and that reads otherwise than what set holds. A file to delete
// has to be the same on disk too, as unsaved text goes with it.
func outdated(set *analysis.WorkspaceSet, req *renameRequest, files []fileEdit) error {
	paths := make([]string, 0, len(files)+len(req.refs))
	for _, f := range files {
		if f.from != "" {
			err := movable(req, f)
			if err != nil {
				return err
			}

			continue
		}

		if f.deleted {
			err := unchangedOnDisk(req, f)
			if err != nil {
				return err
			}
		}

		if !f.created {
			paths = append(paths, f.path)
			continue
		}

		if _, err := req.open.ReadFile(f.path); !errors.Is(err, fs.ErrNotExist) {
			return staleError{f.path}
		}
	}

	for _, ref := range req.refs {
		paths = append(paths, ref.Path)
	}

	for _, path := range slices.Compact(paths) {
		content, err := req.open.ReadFile(path)
		loaded := set.Sources().File(path)

		if err != nil || loaded != nil && !bytes.Equal(content, loaded.Content) {
			return staleError{path}
		}
	}

	return nil
}

// unchangedOnDisk refuses to delete the file of f unless the disk has the text
// that was planned from.
func unchangedOnDisk(req *renameRequest, f fileEdit) error {
	content, err := os.ReadFile(f.path)
	if err == nil && bytes.Equal(content, f.content) {
		return nil
	}

	if _, open := req.open[f.path]; open && err == nil {
		return refused(fmt.Errorf("%s would be deleted and has unsaved changes: save it first", filepath.Base(f.path)))
	}

	return staleError{f.path}
}

// movable refuses to move the file of f unless its new place is free and the
// disk has it, with the text that was planned from where that is rewritten.
func movable(req *renameRequest, f fileEdit) error {
	name := filepath.Base(f.from)

	_, err := os.Lstat(f.path)
	if !errors.Is(err, fs.ErrNotExist) {
		return refused(fmt.Errorf("cannot move %s: %s already exists", name, f.path))
	}

	_, err = os.Lstat(f.from)
	if err != nil {
		if _, open := req.open[f.from]; open {
			return refused(fmt.Errorf("%s is not on disk: save it first", name))
		}

		return staleError{f.from}
	}

	// The bytes of the others move as they are.
	if len(f.changes) == 0 && filepath.Ext(f.from) != ".go" {
		return nil
	}

	content, err := req.open.ReadFile(f.from)
	if err == nil && bytes.Equal(content, f.content) {
		return nil
	}

	if _, open := req.open[f.from]; open && filepath.Ext(f.from) != ".go" {
		return refused(fmt.Errorf("%s has unsaved changes: save it first", name))
	}

	return staleError{f.from}
}

// checkNothingLeft refuses a package move that does not take every file of the
// folder the package is in.
func checkNothingLeft(set *analysis.WorkspaceSet, dir string, files []fileEdit) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("read the package folder: %w", err)
	}

	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())

		switch {
		case entry.IsDir() || slices.ContainsFunc(files, func(f fileEdit) bool { return f.from == path }):
		case filepath.Ext(path) == ".go" && set.Sources().File(path) == nil:
			return staleError{path}
		default:
			return refused(fmt.Errorf("cannot move the package: %s would be left behind", entry.Name()))
		}
	}

	return nil
}

// settled returns the error to reply with after planning, which ended with err
// while the text could change under it.
func (s *server) settled(unchanged context.Context, err error) error {
	// A change on disk that nothing has told of yet: both workspaces take it in.
	stale, ok := errors.AsType[staleError](err)
	if ok {
		err = s.changed([]string{stale.path})
		if err != nil {
			return err
		}

		return rpcError{Code: codeContentModified, Message: stale.path + " changed on disk"}
	}

	if unchanged.Err() != nil {
		return rpcError{Code: codeContentModified, Message: "the text changed while planning"}
	}

	return err
}

// warnOfGenerated tells the user which generated files a rename or another
// change, named by what, changes.
func (s *server) warnOfGenerated(root, what string, paths []string) {
	if len(paths) == 0 {
		return
	}

	names := make([]string, len(paths))
	for i, path := range paths {
		rel, err := filepath.Rel(root, path)
		if err != nil {
			rel = path
		}

		names[i] = rel
	}

	const warning = 2 // MessageType

	s.notify("window/showMessage", map[string]any{
		"type":    warning,
		"message": "The " + what + " changes generated files, whose source needs the same change: " + strings.Join(names, ", "),
	})
}

// plan returns the edits of req, per file, and the generated files among them.
func (s *server) plan(ctx context.Context, req *renameRequest) ([]fileEdit, []string, error) {
	r := s.refactorer

	r.mu.Lock()
	defer r.mu.Unlock()

	err := ctx.Err()
	if err != nil {
		return nil, nil, err
	}

	r.sync(req.open)

	engine, err := r.engine(req.dirs, s.nav.Loading)
	if err != nil {
		return nil, nil, refused(err)
	}

	set := engine.WorkspaceSet()

	// A package move checks what it reads itself.
	if req.target.Kind != navigation.LocalName && !req.movesPackage() {
		err := checkSyntaxErrors(set, req)
		if err != nil {
			return nil, nil, err
		}
	}

	plan, err := planRename(engine, req)
	if err != nil {
		return nil, nil, refused(err)
	}

	files, err := editsOf(set, plan)
	if err != nil {
		return nil, nil, err
	}

	err = outdated(set, req, files)
	if err != nil {
		return nil, nil, err
	}

	// A package move checks every import itself, and keeps the old name where
	// the new one is taken.
	if req.movesPackage() {
		return files, refactor.EditedGeneratedFiles(plan.Changes), checkNothingLeft(set, req.target.Dir(), files)
	}

	err = checkComplete(set, req, plan, files)
	if err != nil {
		return nil, nil, err
	}

	return files, refactor.EditedGeneratedFiles(plan.Changes), checkStillExported(req, files)
}

// planRename picks the planner for what req renames.
func planRename(engine *refactor.DefaultEngine, req *renameRequest) (*types.RefactoringPlan, error) {
	t := req.target

	if req.movesPackage() {
		return engine.MovePackageToFolder(req.root, t.Dir(), req.newName)
	}

	switch t.Kind {
	case navigation.LocalName:
		local := types.RenameLocalRequest{File: t.At.Path, Offset: t.At.Offset, NewName: req.newName}

		plan, err := engine.RenameLocalAcrossConfigs(local)
		if errors.Is(err, refactor.ErrNotLocal) {
			// The use of an embedded type as its field: the type says why not.
			local.Offset = t.Declared.Offset
			return engine.RenameLocalAcrossConfigs(local)
		}

		return plan, err
	case navigation.MethodName:
		return engine.RenameMethodAcrossConfigs(types.RenameMethodRequest{
			TypeName: t.Type, MethodName: t.Name, NewMethodName: req.newName, PackagePath: t.Dir(),
		})
	case navigation.FieldName:
		field := types.RenameFieldRequest{FieldName: t.Name, NewFieldName: req.newName, TypeName: t.Type, PackagePath: t.Dir()}
		if t.Type == "" {
			field.File, field.Offset = t.Declared.Path, t.Declared.Offset
		}

		return engine.RenameFieldAcrossConfigs(field)
	case navigation.PackageName:
		return engine.RenamePackage(engine.WorkspaceSet().Primary().Workspace, types.RenamePackageRequest{
			PackagePath: t.Dir(), NewPackageName: req.newName, UpdateImports: true,
		})
	}

	return engine.RenameSymbolAcrossConfigs(types.RenameSymbolRequest{
		SymbolName: t.Name, NewName: req.newName, Package: t.Dir(), Scope: types.PackageScope,
	})
}

// checkSyntaxErrors refuses the rename when a file the planners leave out for
// its syntax error may name the target.
func checkSyntaxErrors(set *analysis.WorkspaceSet, req *renameRequest) error {
	t := req.target
	tree := set.Sources()
	imported := strconv.Quote(analysis.ComputeImportPath(set.Primary().Workspace, t.Dir()))
	member := t.Kind == navigation.MethodName || t.Kind == navigation.FieldName

	for _, dir := range tree.Dirs() {
		for _, f := range tree.Dir(dir) {
			if f.Err == nil || errors.Is(f.Err, fs.ErrNotExist) {
				continue
			}

			// A member is used through values, so by files that import nothing of it.
			reaches := dir == t.Dir() ||
				t.Kind == navigation.PackageName && bytes.Contains(f.Content, []byte(imported)) ||
				t.Kind != navigation.PackageName && token.IsExported(t.Name) && (member || bytes.Contains(f.Content, []byte(imported)))
			if reaches && (t.Kind == navigation.PackageName || namesIdentifier(f.Content, t.Name)) {
				rel, err := filepath.Rel(req.root, f.Path)
				if err != nil {
					rel = f.Path
				}

				return refused(fmt.Errorf("%s has a syntax error and may use %s", rel, t.Name))
			}
		}
	}

	return nil
}

// namesIdentifier reports whether an identifier in src is name.
func namesIdentifier(src []byte, name string) bool {
	var s scanner.Scanner

	fset := token.NewFileSet()
	s.Init(fset.AddFile("", fset.Base(), len(src)), src, nil, 0)

	for {
		_, tok, lit := s.Scan()

		switch {
		case tok == token.EOF:
			return false
		case tok == token.IDENT && lit == name:
			return true
		}
	}
}

// editsOf groups the changes of plan by file, against the text set holds.
func editsOf(set *analysis.WorkspaceSet, plan *types.RefactoringPlan) ([]fileEdit, error) {
	byFile := make(map[string][]types.Change)
	moved := make(map[string]bool) // the files that move away

	for _, c := range plan.Changes {
		byFile[c.File] = append(byFile[c.File], c)

		if c.MovedFrom != "" {
			moved[c.MovedFrom] = true
		}
	}

	out := make([]fileEdit, 0, len(byFile))

	for _, path := range slices.Sorted(maps.Keys(byFile)) {
		changes := byFile[path]
		slices.SortFunc(changes, func(a, b types.Change) int { return cmp.Or(cmp.Compare(a.Start, b.Start), cmp.Compare(a.End, b.End)) })
		changes = slices.CompactFunc(changes, func(a, b types.Change) bool {
			return a.Start == b.Start && a.End == b.End && a.NewText == b.NewText
		})

		if moved[path] {
			continue // the deletion that is part of its move
		}

		if changes[0].MovedFrom != "" {
			f, err := movedFile(changes[0])
			if err != nil {
				return nil, err
			}

			out = append(out, f)

			continue
		}

		file := set.Sources().File(path)
		if file == nil && len(changes) == 1 && changes[0].End == 0 {
			_, err := os.Stat(path)
			if errors.Is(err, fs.ErrNotExist) {
				out = append(out, fileEdit{path: path, created: true, changes: changes})
				continue
			}
		}

		if file == nil {
			return nil, fmt.Errorf("plan changes %s, which is not loaded", path)
		}

		if slices.ContainsFunc(changes, func(c types.Change) bool { return c.Delete }) {
			out = append(out, fileEdit{path: path, deleted: true, content: file.Content})
			continue
		}

		at := 0
		for _, c := range changes {
			if c.Start < at || c.End > len(file.Content) || string(file.Content[c.Start:c.End]) != c.OldText {
				return nil, fmt.Errorf("plan does not fit the text of %s", path)
			}

			at = c.End
		}

		out = append(out, fileEdit{path: path, content: file.Content, changes: changes})
	}

	return out, nil
}

// movedFile is the move of the file that c creates.
func movedFile(c types.Change) (fileEdit, error) {
	f := fileEdit{path: c.File, from: c.MovedFrom, content: []byte(c.MovedText)}

	if c.NewText == c.MovedText {
		return f, nil
	}

	if !utf8.Valid(f.content) {
		return f, refused(fmt.Errorf("cannot move %s: it is not text, and would be rewritten", filepath.Base(f.from)))
	}

	f.changes = []types.Change{{File: f.from, End: len(f.content), OldText: c.MovedText, NewText: c.NewText}}

	return f, nil
}

// checkComplete refuses a plan that leaves a use as it is, which the planners
// can do without saying so.
func checkComplete(set *analysis.WorkspaceSet, req *renameRequest, plan *types.RefactoringPlan, files []fileEdit) error {
	t := req.target

	// A package rename lists the imports it keeps under the old name.
	if t.Kind != navigation.PackageName && len(plan.SkippedSites) > 0 {
		site := plan.SkippedSites[0]

		file, err := filepath.Rel(req.root, site.File)
		if err != nil {
			file = site.File
		}

		return refused(fmt.Errorf("cannot rename %s: %s:%d cannot be rewritten: %s", t.Name, file, site.Line, site.Reason))
	}

	for _, ref := range req.refs {
		i := slices.IndexFunc(files, func(f fileEdit) bool { return f.path == ref.Path })

		var covered bool

		switch {
		case t.Kind == navigation.PackageName:
			// An import keeps its path, and only the files below root are read.
			covered = set.Sources().File(ref.Path) != nil
		case i >= 0:
			covered = slices.ContainsFunc(files[i].changes, func(c types.Change) bool { return c.Start <= ref.Offset && ref.Offset < c.End })
		}

		if covered {
			continue
		}

		content, err := req.open.ReadFile(ref.Path)
		if err != nil {
			return fmt.Errorf("read a use: %w", err)
		}

		return refused(fmt.Errorf("cannot rename %s: the use at %s would be left out", t.Name, placeIn(req.root, content, ref)))
	}

	return nil
}

type documentEdit struct {
	// Kind and URI are those of an operation on a file, which has no edits.
	Kind         string `json:"kind,omitempty"`
	URI          string `json:"uri,omitempty"`
	OldURI       string `json:"oldUri,omitempty"`
	NewURI       string `json:"newUri,omitempty"`
	TextDocument struct {
		URI     string `json:"uri"`
		Version *int   `json:"version"`
	} `json:"textDocument"`
	Edits []textEdit `json:"edits"`
}

// fileOperation is the creation or deletion of the file at path, by kind.
func fileOperation(kind, path string) documentEdit {
	return documentEdit{Kind: kind, URI: uriOf(path)}
}

// workspaceEditOf renders files as the client takes them, with the versions of
// the open documents the edits are for.
func (s *server) workspaceEditOf(files []fileEdit, versions map[string]int) workspaceEdit {
	edits := make(map[string][]textEdit, len(files))

	for _, f := range files {
		of := make([]textEdit, len(f.changes))
		for i, c := range f.changes {
			of[i] = textEdit{Range: s.span(f.content, navigation.Location{Path: f.path, Offset: c.Start, End: c.End}), NewText: c.NewText}
		}

		edits[f.path] = of
	}

	return s.editOfFiles(edits, versions)
}

// editOfFiles is the edits of files by path, as documentChanges or changes.
func (s *server) editOfFiles(files map[string][]textEdit, versions map[string]int) workspaceEdit {
	var out workspaceEdit

	if !s.documentChanges {
		out.Changes = make(map[string][]textEdit, len(files))
	}

	for _, path := range slices.Sorted(maps.Keys(files)) {
		if !s.documentChanges {
			out.Changes[uriOf(path)] = files[path]
			continue
		}

		d := documentEdit{Edits: files[path]}
		d.TextDocument.URI = uriOf(path)

		version, ok := versions[path]
		if ok {
			d.TextDocument.Version = &version
		}

		out.DocumentChanges = append(out.DocumentChanges, d)
	}

	return out
}
