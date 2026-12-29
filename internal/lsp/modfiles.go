package lsp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/navigation"
)

// Module files are not Go source: their requests are answered here, and never
// by the features for Go.

const (
	modName  = "go.mod"
	workName = "go.work"

	sourceGoList = "go list"
)

type moduleDocument struct {
	path    string
	content []byte
	version int
}

// moduleDocuments is the open module files and what is wrong with them. It is
// safe for concurrent use.
type moduleDocuments struct {
	mu       sync.Mutex
	open     map[string]moduleDocument
	problems map[string]checked // until the next change
	epoch    context.Context    // ends with the next change
	end      context.CancelFunc
	wake     chan struct{}
}

// checked is what was found in the text of a module file.
type checked struct {
	text     string
	problems []problem
}

// problem is something wrong in a module file, at the bytes from start to end.
type problem struct {
	start, end int
	source     string
	message    string
	missing    string // the imported package that no requirement provides
}

func newModuleDocuments(ctx context.Context) *moduleDocuments {
	m := &moduleDocuments{open: make(map[string]moduleDocument), problems: make(map[string]checked), wake: make(chan struct{}, 1)}
	m.epoch, m.end = context.WithCancel(ctx)

	return m
}

// recheck has the open module files looked at again, ending the work under way.
func (m *moduleDocuments) recheck(ctx context.Context) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.end()
	m.epoch, m.end = context.WithCancel(ctx)
	clear(m.problems)
	signal(m.wake)
}

// text returns the text of the module file at path, saved or not. A file that is
// neither open nor on disk has a nil text.
func (m *moduleDocuments) text(path string) (content []byte, version int, open bool, err error) {
	m.mu.Lock()
	doc, open := m.open[path]
	m.mu.Unlock()

	if open {
		return doc.content, doc.version, true, nil
	}

	content, err = os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, 0, false, nil
	}

	if err != nil {
		return nil, 0, false, fmt.Errorf("read a module file: %w", err)
	}

	return content, 0, false, nil
}

// moduleFileChanged follows the open module file at path, whose text is that of
// didOpen or the last of changes.
func (s *server) moduleFileChanged(method, path, text string, version int, changes []contentChange) {
	if method == "textDocument/didChange" {
		if len(changes) == 0 {
			return
		}

		text = changes[len(changes)-1].Text
	}

	m := s.moduleDocs

	m.mu.Lock()
	if method == "textDocument/didClose" {
		delete(m.open, path)

		if s.publishes {
			s.notify("textDocument/publishDiagnostics", map[string]any{"uri": uriOf(path), "diagnostics": []diagnostic{}})
		}
	} else {
		m.open[path] = moduleDocument{path: path, content: []byte(text), version: version}
	}
	m.mu.Unlock()

	m.recheck(s.ctx)
}

// checkModuleFiles publishes what is wrong with the open module files, once no
// change has come for a while.
func (s *server) checkModuleFiles() {
	m := s.moduleDocs

	for {
		select {
		case <-m.wake:
		case <-s.ctx.Done():
			return
		}

		quiet := time.NewTimer(settle)

		for waiting := true; waiting; {
			select {
			case <-m.wake:
				quiet.Reset(settle)
			case <-quiet.C:
				waiting = false
			case <-s.ctx.Done():
				return
			}
		}

		m.mu.Lock()
		ctx, docs := m.epoch, slices.Collect(maps.Values(m.open))
		m.mu.Unlock()

		for _, doc := range docs {
			if name := filepath.Base(doc.path); name != modName && name != workName {
				continue
			}

			err := s.recovered(func() error { return s.publishModuleFile(ctx, doc) })

			if ctx.Err() != nil {
				break // woken again
			}

			if err != nil {
				s.logger.Error("checking a module file failed", "file", doc.path, "err", err)
			}
		}
	}
}

func (s *server) publishModuleFile(ctx context.Context, doc moduleDocument) error {
	found, err := s.problemsOf(ctx, doc)
	if err != nil {
		return err
	}

	items := s.problemDiagnostics(doc.content, found)

	m := s.moduleDocs

	m.mu.Lock()
	defer m.mu.Unlock()

	now, open := m.open[doc.path]
	if open && ctx.Err() == nil {
		s.notify("textDocument/publishDiagnostics", map[string]any{"uri": uriOf(doc.path), "version": now.version, "diagnostics": items})
	}

	return nil
}

func (s *server) problemDiagnostics(content []byte, found []problem) []diagnostic {
	items := make([]diagnostic, 0, len(found))
	for _, p := range found {
		items = append(items, s.problemDiagnostic(content, p))
	}

	return items
}

func (s *server) problemDiagnostic(content []byte, p problem) diagnostic {
	return diagnostic{
		Range:    s.span(content, navigation.Location{Offset: p.start, End: p.end}),
		Severity: navigation.SeverityError, Source: p.source, Message: p.message,
	}
}

// problemsOf returns what is wrong with doc.
func (s *server) problemsOf(ctx context.Context, doc moduleDocument) ([]problem, error) {
	m := s.moduleDocs

	m.mu.Lock()
	known, ok := m.problems[doc.path]
	epoch := m.epoch
	m.mu.Unlock()

	if ok && known.text == string(doc.content) {
		return known.problems, nil
	}

	var (
		found []problem
		err   error
	)

	switch filepath.Base(doc.path) {
	case modName:
		found, err = s.modProblems(ctx, doc.path, doc.content)
	case workName:
		found, err = s.workProblems(ctx, doc.path, doc.content)
	}

	if err != nil {
		return nil, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if epoch.Err() == nil {
		m.problems[doc.path] = checked{text: string(doc.content), problems: found}
	}

	return found, nil
}

// lineProblem is a problem of the whole line.
func lineProblem(line *modfile.Line, source, message string) problem {
	return problem{start: line.Start.Byte, end: line.End.Byte, source: source, message: message}
}

// syntaxProblems are the errors of parsing content, each to the end of its line.
func syntaxProblems(content []byte, err error) []problem {
	list, ok := errors.AsType[modfile.ErrorList](err)
	if !ok {
		list = modfile.ErrorList{{Err: err}}
	}

	out := make([]problem, len(list))

	for i, e := range list {
		start := min(e.Pos.Byte, len(content))

		end := bytes.IndexByte(content[start:], '\n')
		if end < 0 {
			end = len(content) - start
		}

		out[i] = problem{start: start, end: start + end, source: navigation.SourceSyntax, message: e.Err.Error()}
	}

	return out
}

// missingFolders are the replacements in the file at path by folders that hold
// no module, which go list passes over.
func missingFolders(path string, replaces []*modfile.Replace) []problem {
	var out []problem

	for _, r := range replaces {
		if r.New.Version == "" && !analysis.HasGoMod(folderOf(path, r.New.Path)) {
			out = append(out, lineProblem(r.Syntax, sourceGoList, "there is no go.mod in "+r.New.Path))
		}
	}

	return out
}

// folderOf is the folder that the module file at path calls name.
func folderOf(path, name string) string {
	name = filepath.FromSlash(name)
	if filepath.IsAbs(name) {
		return filepath.Clean(name)
	}

	return filepath.Join(filepath.Dir(path), name)
}

// workOf returns the go.work file that uses the module in dir, with its text,
// or "" when none does.
func (s *server) workOf(dir string) (path string, content []byte, parsed *modfile.WorkFile, err error) {
	if os.Getenv("GOWORK") == "off" {
		return "", nil, nil, nil
	}

	path = analysis.GoWorkFile(dir)
	if path == "" {
		return "", nil, nil, nil
	}

	content, _, _, err = s.moduleDocs.text(path)
	if err != nil {
		return "", nil, nil, err
	}

	parsed, parseErr := modfile.ParseWork(path, content, nil)
	if parseErr != nil {
		return "", nil, nil, nil //nolint:nilerr // the errors are of that file
	}

	uses := slices.ContainsFunc(parsed.Use, func(u *modfile.Use) bool { return folderOf(path, u.Path) == dir })
	if !uses {
		return "", nil, nil, nil
	}

	return path, content, parsed, nil
}

// offlineCopy copies what go commands on the go.mod file at path, whose text is
// content, read and write, with the go.work that uses it. They stay off the
// network.
func (s *server) offlineCopy(path string, content []byte) (*goCopy, error) {
	dir := filepath.Dir(path)

	work, text, _, err := s.workOf(dir)
	if err != nil {
		return nil, err
	}

	unsaved := s.nav.Unsaved()

	if work != "" {
		unsaved[path] = content

		return copyWork(dir, work, text, unsaved, offline())
	}

	sum, _, _, err := s.moduleDocs.text(filepath.Join(dir, "go.sum"))
	if err != nil {
		return nil, err
	}

	env := offline()
	// Not in a go.work: its copy lies elsewhere, away from the vendor folder.
	if vendored(path, content) {
		env = append(env, modFlag("vendor"))
	}

	return copyModule(dir, content, sum, unsaved, env)
}

// provides reports whether the package at path is one of the standard library,
// of the module of file, of a module of its go.work or of one it requires.
func provides(path string, file *modfile.File, siblings []string) bool {
	first, _, _ := strings.Cut(path, "/")
	if !strings.Contains(first, ".") {
		return true
	}

	_, required := requirementOf(path, file)

	return required || slices.ContainsFunc(siblings, func(m string) bool { return underModule(m, path) }) ||
		file.Module != nil && underModule(file.Module.Mod.Path, path)
}

// underModule reports whether the import path is the module's or below it.
func underModule(modulePath, path string) bool {
	return path == modulePath || strings.HasPrefix(path, modulePath+"/")
}

// requirementOf returns the requirement of file for the module that would hold
// the package at path.
func requirementOf(path string, file *modfile.File) (found *modfile.Require, ok bool) {
	for _, r := range file.Require {
		if underModule(r.Mod.Path, path) && (found == nil || len(r.Mod.Path) > len(found.Mod.Path)) {
			found = r
		}
	}

	return found, found != nil
}

// siblings returns the paths of the modules of the go.work that uses dir.
func (s *server) siblings(dir string) ([]string, error) {
	work, _, parsed, err := s.workOf(dir)
	if err != nil || work == "" {
		return nil, err
	}

	var out []string

	for _, use := range parsed.Use {
		content, _, _, err := s.moduleDocs.text(filepath.Join(folderOf(work, use.Path), modName))
		if err != nil {
			return nil, err
		}

		path := modfile.ModulePath(content)
		if path != "" {
			out = append(out, path)
		}
	}

	return out, nil
}

// listed is what go list says of a package.
type listed struct {
	ImportPath string
	Module     *struct{ Main bool }
	Error      *struct{ Err string }
}

// modProblems returns the errors of the syntax of the go.mod file at path, else
// those of loading the packages of its module with it, without the network.
func (s *server) modProblems(ctx context.Context, path string, content []byte) ([]problem, error) {
	file, err := modfile.Parse(path, content, nil)
	if err != nil {
		return syntaxProblems(content, err), nil
	}

	if file.Module == nil {
		return []problem{{source: navigation.SourceSyntax, message: "no module line"}}, nil
	}

	missing := missingFolders(path, file.Replace)
	if len(missing) > 0 {
		return missing, nil
	}

	c, err := s.offlineCopy(path, content)
	if err != nil {
		return nil, err
	}
	defer c.remove()

	out, err := c.run(ctx, []string{"list"}, "-e", "-deps", "-test", "-json=ImportPath,Module,Error", "./...")

	failed, ok := errors.AsType[*goFailure](err)
	if ok {
		return []problem{failedProblem(c, path, file, failed)}, nil
	}

	if err != nil {
		return nil, err
	}

	siblings, err := s.siblings(filepath.Dir(path))
	if err != nil {
		return nil, err
	}

	return packageProblems(out, file, siblings)
}

// packageProblems are the errors in the output of go list that the go.mod file
// explains. Those of the module's own packages show in their files.
func packageProblems(out []byte, file *modfile.File, siblings []string) ([]problem, error) {
	var found []problem

	seen := make(map[string]bool)

	for decoder := json.NewDecoder(bytes.NewReader(out)); decoder.More(); {
		var pkg listed

		err := decoder.Decode(&pkg)
		if err != nil {
			return nil, fmt.Errorf("read what go list says: %w", err)
		}

		own := pkg.Module != nil && pkg.Module.Main || underModule(file.Module.Mod.Path, pkg.ImportPath)
		first, _, _ := strings.Cut(pkg.ImportPath, "/")

		if pkg.Error == nil || own || !strings.Contains(first, ".") {
			continue
		}

		p := lineProblem(file.Module.Syntax, sourceGoList, pkg.Error.Err)

		required, ok := requirementOf(pkg.ImportPath, file)

		switch {
		case ok:
			p = lineProblem(required.Syntax, sourceGoList, pkg.Error.Err)
		case !provides(pkg.ImportPath, file, siblings):
			p.message = pkg.ImportPath + " is imported, but no requirement provides it"
			p.missing = pkg.ImportPath
		}

		if !seen[p.message] {
			seen[p.message] = true
			found = append(found, p)
		}
	}

	return found, nil
}

// failedProblem places what a failed go command said of the go.mod file at path
// on the requirement it names, else on the module line.
func failedProblem(c *goCopy, path string, file *modfile.File, failed *goFailure) problem {
	// go names the copy in full, or from the folder it runs in.
	copied := filepath.Join(c.dir, modName)
	said := strings.ReplaceAll(failed.said, copied, path)

	if relative, err := filepath.Rel(c.in, copied); err == nil {
		said = strings.ReplaceAll(said, relative, path)
	}

	message := strings.TrimPrefix(said, "go: ")

	line := file.Module.Syntax

	for _, r := range file.Require {
		if strings.Contains(message, r.Mod.Path+"@") {
			line = r.Syntax
		}
	}

	return lineProblem(line, sourceGoList, message)
}

// workProblems returns the errors of the syntax of the go.work file at path,
// else those of loading its modules, without the network.
func (s *server) workProblems(ctx context.Context, path string, content []byte) ([]problem, error) {
	file, err := modfile.ParseWork(path, content, nil)
	if err != nil {
		return syntaxProblems(content, err), nil
	}

	found := missingFolders(path, file.Replace)

	for _, use := range file.Use {
		if !analysis.HasGoMod(folderOf(path, use.Path)) {
			found = append(found, lineProblem(use.Syntax, sourceGoList, "there is no go.mod in "+use.Path))
		}
	}

	if len(found) > 0 || len(file.Use) == 0 {
		return found, nil
	}

	in := folderOf(path, file.Use[0].Path)

	c, err := copyWork(in, path, content, s.nav.Unsaved(), offline())
	if err != nil {
		return nil, err
	}
	defer c.remove()

	_, err = c.run(ctx, []string{"list"}, "-m")

	failed, ok := errors.AsType[*goFailure](err)
	if !ok {
		return nil, err
	}

	// On the line of the module that is named, else of the go version.
	at := problem{source: sourceGoList, message: strings.TrimPrefix(failed.said, "go: ")}
	if file.Go != nil {
		at = lineProblem(file.Go.Syntax, at.source, at.message)
	}

	for _, use := range file.Use {
		// go names the folder from where it runs.
		short, err := filepath.Rel(in, folderOf(path, use.Path))
		if err != nil {
			return nil, fmt.Errorf("place an error of the go.work: %w", err)
		}

		if strings.Contains(at.message, "module "+short+" listed") {
			at = lineProblem(use.Syntax, at.source, at.message)
		}
	}

	return []problem{at}, nil
}

// moduleMethod answers a request about the module file doc.
type moduleMethod func(s *server, ctx context.Context, doc moduleDocument, params json.RawMessage) (any, error)

// moduleMethods are what module files have. Every other method answers null.
var moduleMethods = map[string]moduleMethod{
	"textDocument/codeAction":   (*server).moduleCodeAction,
	"textDocument/diagnostic":   (*server).moduleDiagnostic,
	"textDocument/documentLink": (*server).moduleLinks,
	"textDocument/formatting":   (*server).moduleFormatting,
	"textDocument/hover":        (*server).moduleHover,
}

// apartFromPackages returns how to answer m when it is a command or about a
// module file. Neither holds a snapshot, which would keep edits waiting.
func (s *server) apartFromPackages(m message) (answer func(context.Context) (any, error), ok bool) {
	// The prompted commands read the packages, and are methods.
	if m.Method == executeCommandMethod && !runsPrompted(m.Params) {
		return func(ctx context.Context) (any, error) { return s.executeCommand(ctx, m.Params) }, true
	}

	_, known := methods[m.Method]
	if !known {
		return nil, false
	}

	var p positionParams

	err := json.Unmarshal(m.Params, &p)
	if err != nil {
		return nil, false // the method says what is wrong
	}

	path, err := pathOf(p.TextDocument.URI)
	if err != nil || !analysis.IsModuleFile(path) {
		return nil, false
	}

	// The text as it is now, when the request was sent.
	content, version, _, err := s.moduleDocs.text(path)
	doc := moduleDocument{path: path, content: content, version: version}
	method := moduleMethods[m.Method]

	return func(ctx context.Context) (any, error) {
		if err != nil || method == nil {
			return nil, err
		}

		return method(s, ctx, doc, m.Params)
	}, true
}

// moduleFormatting is how go mod and go work format. A file with a syntax error
// stays as it is, which the diagnostics explain.
func (s *server) moduleFormatting(_ context.Context, doc moduleDocument, _ json.RawMessage) (any, error) {
	var syntax *modfile.FileSyntax

	switch filepath.Base(doc.path) {
	case modName:
		file, err := modfile.Parse(doc.path, doc.content, nil)
		if err != nil {
			return []textEdit{}, nil //nolint:nilerr // see above
		}

		syntax = file.Syntax
	case workName:
		file, err := modfile.ParseWork(doc.path, doc.content, nil)
		if err != nil {
			return []textEdit{}, nil //nolint:nilerr // see above
		}

		syntax = file.Syntax
	default:
		return []textEdit{}, nil
	}

	return s.lineEdits(doc.content, string(modfile.Format(syntax))), nil
}

func (s *server) moduleDiagnostic(ctx context.Context, doc moduleDocument, _ json.RawMessage) (any, error) {
	found, err := s.problemsOf(ctx, doc)
	if err != nil {
		return nil, err
	}

	return report{Kind: "full", Items: s.problemDiagnostics(doc.content, found)}, nil
}

// parsedMod returns doc parsed, an empty file unless it is a go.mod that parses.
func parsedMod(doc moduleDocument) *modfile.File {
	if filepath.Base(doc.path) == modName {
		file, err := modfile.Parse(doc.path, doc.content, nil)
		if err == nil {
			return file
		}
	}

	return &modfile.File{}
}

// private returns the patterns of GOPRIVATE, whose modules pkg.go.dev has no
// page of.
func private(ctx context.Context, dir string) (string, error) {
	// go env needs no newer toolchain than this one, which the folder may ask for.
	c := &goCopy{in: dir, env: append(offline(), "GOTOOLCHAIN=local")}

	out, err := c.run(ctx, []string{"env"}, "GOPRIVATE")
	if err != nil {
		return "", fmt.Errorf("read GOPRIVATE: %w", err)
	}

	return strings.TrimSpace(string(out)), nil
}

// takenFor returns the module that the build takes for r: the one that replaces it,
// unless that is a folder.
func takenFor(file *modfile.File, r *modfile.Require) module.Version {
	found := r.Mod

	for _, rep := range file.Replace {
		if rep.Old.Path == r.Mod.Path && rep.New.Version != "" && (rep.Old.Version == "" || rep.Old.Version == r.Mod.Version) {
			found = rep.New
		}
	}

	return found
}

func pageOf(m module.Version) string {
	return "https://pkg.go.dev/mod/" + m.Path + "@" + m.Version
}

func (s *server) moduleLinks(ctx context.Context, doc moduleDocument, _ json.RawMessage) (any, error) {
	links := []documentLink{}

	file := parsedMod(doc)
	if len(file.Require) == 0 {
		return links, nil
	}

	hidden, err := private(ctx, filepath.Dir(doc.path))
	if err != nil {
		return nil, err
	}

	for _, r := range file.Require {
		target := takenFor(file, r)
		line := doc.content[r.Syntax.Start.Byte:r.Syntax.End.Byte]

		at := bytes.Index(line, []byte(r.Mod.Path))
		if at < 0 || module.MatchPrefixPatterns(hidden, target.Path) {
			continue
		}

		start := r.Syntax.Start.Byte + at
		where := navigation.Location{Offset: start, End: start + len(r.Mod.Path)}
		links = append(links, documentLink{Range: s.span(doc.content, where), Target: pageOf(target)})
	}

	return links, nil
}

// moduleHover says of the requirement at the cursor why the module needs it,
// and of a use line of a go.work which module is there.
func (s *server) moduleHover(ctx context.Context, doc moduleDocument, params json.RawMessage) (any, error) {
	var p positionParams

	err := json.Unmarshal(params, &p)
	if err != nil {
		return nil, rpcError{Code: codeInvalidParams, Message: err.Error()}
	}

	offset, err := s.encoding.offset(doc.content, p.Position)
	if err != nil {
		return nil, rpcError{Code: codeInvalidParams, Message: err.Error()}
	}

	if filepath.Base(doc.path) == workName {
		return s.useHover(doc, offset)
	}

	file := parsedMod(doc)
	required := file.Require

	i := slices.IndexFunc(required, func(r *modfile.Require) bool {
		return r.Syntax.Start.Byte <= offset && offset <= r.Syntax.End.Byte
	})
	if i < 0 {
		return nil, nil //nolint:nilnil // null says there is nothing to show
	}

	r := required[i]

	title := r.Mod.Path + " " + r.Mod.Version
	if r.Indirect {
		title += " (indirect)"
	}

	why, err := s.why(ctx, doc, r.Mod.Path)
	if err != nil {
		return nil, err
	}

	hidden, err := private(ctx, filepath.Dir(doc.path))
	if err != nil {
		return nil, err
	}

	parts := []string{title}
	if why != "" {
		parts = append(parts, why)
	}

	if target := takenFor(file, r); !module.MatchPrefixPatterns(hidden, target.Path) {
		parts = append(parts, pageOf(target))
	}

	contents := markupContent{Kind: "plaintext", Value: strings.Join(parts, "\n\n")}
	if s.markdown {
		contents.Kind = "markdown"
	}

	where := navigation.Location{Offset: r.Syntax.Start.Byte, End: r.Syntax.End.Byte}

	return hover{Contents: contents, Range: s.span(doc.content, where)}, nil
}

func (s *server) useHover(doc moduleDocument, offset int) (any, error) {
	file, err := modfile.ParseWork(doc.path, doc.content, nil)
	if err != nil {
		return nil, nil //nolint:nilnil,nilerr // the diagnostics have the errors
	}

	i := slices.IndexFunc(file.Use, func(u *modfile.Use) bool {
		return u.Syntax.Start.Byte <= offset && offset <= u.Syntax.End.Byte
	})
	if i < 0 {
		return nil, nil //nolint:nilnil // null says there is nothing to show
	}

	line := file.Use[i].Syntax

	content, _, _, err := s.moduleDocs.text(filepath.Join(folderOf(doc.path, file.Use[i].Path), modName))
	if err != nil {
		return nil, err
	}

	path := modfile.ModulePath(content)
	if path == "" {
		return nil, nil //nolint:nilnil // no module there, which the diagnostics say
	}

	where := navigation.Location{Offset: line.Start.Byte, End: line.End.Byte}

	return hover{Contents: markupContent{Kind: "plaintext", Value: path}, Range: s.span(doc.content, where)}, nil
}

// why is what go mod why says of the module at path, "" when it cannot tell
// without the network.
func (s *server) why(ctx context.Context, doc moduleDocument, path string) (string, error) {
	// go mod why -m reads the module cache, which a vendored module needs none of.
	if vendored(doc.path, doc.content) {
		return "", nil
	}

	c, err := s.offlineCopy(doc.path, doc.content)
	if err != nil {
		return "", err
	}
	defer c.remove()

	out, err := c.run(ctx, []string{"mod", "why"}, "-m", path)

	failed, ok := errors.AsType[*goFailure](err)
	if ok {
		s.logger.Debug("go mod why", "module", path, "err", failed)
		return "", nil
	}

	if err != nil {
		return "", err
	}

	_, chain, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")

	switch {
	case strings.HasPrefix(chain, "("):
		return "No package of the module needs it.", nil
	case s.markdown:
		return "Needed through:\n\n```\n" + chain + "\n```", nil
	}

	return "Needed through:\n" + chain, nil
}
