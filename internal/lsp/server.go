// Package lsp serves completion, signature help, go to definition, type definition
// and implementations, find references, rename, hover, call and type hierarchies,
// symbols, highlights, folding and selection ranges, links, inlay hints, semantic
// tokens, diagnostics, quick fixes, refactorings, formatting and organized imports
// over the Language Server Protocol, and checks, formats and tidies go.mod and
// go.work. It answers for the text of open documents. Edits to other files it
// learns from the client, or else by watching the folders.
package lsp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"runtime/debug"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/navigation"
	"github.com/mamaar/gorefactor/pkg/watch"
)

// queued bounds the messages read ahead. A client that sends more while an
// edit waits for running lookups also waits for its cancellations to be seen.
const queued = 1024

// Serve answers the client on in and out until it sends exit or closes in.
// Requests are answered concurrently, each for the text as it was when sent.
// Work under way when it returns is told to stop and not waited for.
func Serve(in io.Reader, out io.Writer, logger *slog.Logger) error {
	wait, err := answerClient(in, out, logger)

	// What runs has been told to end: go commands are killed and their copies removed.
	ended := make(chan struct{})

	go func() {
		wait()
		close(ended)
	}()

	select {
	case <-ended:
	case <-time.After(exitGrace):
		logger.Warn("leaving work behind")
	}

	return err
}

// exitGrace is how long an editor that leaves may be kept waiting.
const exitGrace = 5 * time.Second

// answerClient is Serve, and returns what waits for the goroutines it started to end.
func answerClient(in io.Reader, out io.Writer, logger *slog.Logger) (wait func(), err error) {
	s := &server{conn: newConn(out, logger), encoding: utf16Encoding, unwatch: func() {}, editions: make(map[string]edition)}
	s.diagnosis = newDiagnosis(s.ctx)
	s.refactorer = newRefactorer(logger)
	s.moduleDocs = newModuleDocuments(s.ctx)
	queue := make(chan message, queued)

	defer s.stop(nil)

	wait = func() {
		s.requests.Wait()
		s.background.Wait()
	}

	var readErr error

	go func() {
		defer close(queue)

		readErr = s.read(bufio.NewReader(in), queue)
	}()

	for {
		select {
		case <-s.ctx.Done():
			return wait, context.Cause(s.ctx)
		case m, ok := <-queue:
			switch {
			case !ok:
				s.requests.Wait()
				return wait, readErr
			case m.Method == "exit" && !s.shutdown:
				return wait, errors.New("exit without shutdown")
			case m.Method == "exit":
				return wait, nil
			}

			s.handle(m)
		}
	}
}

// fullSync is the TextDocumentSyncKind for changes that carry the whole text.
const fullSync = 1

// server takes in the client's messages in order. What it holds is set and
// read by that loop, and only read by the requests it starts.
type server struct {
	*conn

	requests   sync.WaitGroup
	background sync.WaitGroup // watching, loading and asking the client

	encoding      encoding
	markdown      bool                  // the client shows Markdown in a hover
	nestedSymbols bool                  // and symbols within symbols
	nav           *navigation.Navigator // set by initialize
	shutdown      bool
	diagnosis     *diagnosis
	refactorer    *refactorer
	// documentChanges says that edits may name the version of a document.
	documentChanges bool
	resolvesActions bool // the client asks for the edit of a code action later
	publishes       bool // the client takes diagnostics unasked
	relates         bool // and their related locations
	moduleDocs      *moduleDocuments
	appliesEdits    bool // the client applies edits when asked
	createsFiles    bool // and creates files
	deletesFiles    bool // and deletes them
	renamesFiles    bool // and renames them
	disablesActions bool // the client lists actions it cannot run
	prompts         bool // the client asks what a command needs, and applies edits
	completions     completionSupport

	foldsLines        bool // the client folds whole lines only
	signatureMarkdown bool // it shows Markdown in signature help
	semanticSupport   tokenSupport

	configurable   bool // the client can be asked for its settings
	refreshesHints bool // and told to ask for hints again
	initialHints   map[string]bool
	hints          atomic.Pointer[map[string]bool] // those shown

	// editions holds for a document asked about what ends with its next edit.
	editions map[string]edition

	folders          []string
	clientWatches    bool // the client tells of changed files
	relativePatterns bool // and of those in a folder it is given
	unwatch          context.CancelFunc
	registrations    int    // made of files above the folders
	aboveID          string // the one in force

	loadMu sync.Mutex
	loads  int           // loads under way
	shown  int           // progress reports started, which names them
	loaded chan struct{} // closed when there are none left
}

// edition lasts while a document's text does not change.
type edition struct {
	ctx context.Context
	end context.CancelFunc
}

// overtaken are the requests an editor sends again once their document changes,
// so that the answer for the text before is of no use.
var overtaken = map[string]bool{
	"textDocument/documentHighlight":    true,
	"textDocument/documentLink":         true,
	"textDocument/foldingRange":         true,
	"textDocument/inlayHint":            true,
	"textDocument/semanticTokens/full":  true,
	"textDocument/semanticTokens/range": true,
	"textDocument/signatureHelp":        true,
}

// method answers a request from snap, stopping early once ctx ends.
type method func(s *server, ctx context.Context, snap *navigation.Snapshot, params json.RawMessage) (any, error)

var methods = map[string]method{
	"callHierarchy/incomingCalls":       (*server).incomingCalls,
	"callHierarchy/outgoingCalls":       (*server).outgoingCalls,
	"completionItem/resolve":            (*server).resolveCompletion,
	"codeAction/resolve":                (*server).resolveCodeAction,
	commandResolveMethod:                (*server).resolveCommand,
	executeCommandMethod:                (*server).executePrompted,
	"textDocument/codeAction":           (*server).codeAction,
	"textDocument/completion":           (*server).completion,
	"textDocument/definition":           (*server).definition,
	"textDocument/diagnostic":           (*server).diagnostic,
	"textDocument/documentHighlight":    (*server).documentHighlight,
	"textDocument/documentLink":         (*server).documentLink,
	"textDocument/documentSymbol":       (*server).documentSymbol,
	"textDocument/foldingRange":         (*server).foldingRange,
	"textDocument/formatting":           (*server).formatting,
	"textDocument/hover":                (*server).hover,
	"textDocument/implementation":       (*server).implementation,
	"textDocument/inlayHint":            (*server).inlayHint,
	"textDocument/prepareCallHierarchy": (*server).prepareCallHierarchy,
	"textDocument/prepareRename":        (*server).prepareRename,
	"textDocument/prepareTypeHierarchy": (*server).prepareTypeHierarchy,
	"textDocument/rangeFormatting":      (*server).rangeFormatting,
	"textDocument/references":           (*server).references,
	"textDocument/rename":               (*server).rename,
	"textDocument/selectionRange":       (*server).selectionRange,
	"textDocument/semanticTokens/full":  (*server).semanticTokens,
	"textDocument/semanticTokens/range": (*server).semanticTokens,
	"textDocument/signatureHelp":        (*server).signatureHelp,
	"textDocument/typeDefinition":       (*server).typeDefinition,
	"typeHierarchy/subtypes":            (*server).subtypes,
	"typeHierarchy/supertypes":          (*server).supertypes,
	"workspace/symbol":                  (*server).workspaceSymbol,
}

// recovered runs f, and returns a panic in it as an error.
func (s *server) recovered(f func() error) (err error) {
	defer func() {
		p := recover()
		if p == nil {
			return
		}

		s.logger.Error("panic", "value", p, "stack", string(debug.Stack()))
		err = fmt.Errorf("panic: %v", p)
	}()

	return f()
}

func (s *server) handle(m message) {
	if m.ID == nil {
		err := s.recovered(func() error { return s.notified(m) })
		if err != nil {
			s.logger.Error("notification failed", "method", m.Method, "err", err)
		}

		return
	}

	if m.request != nil {
		err := s.recovered(func() error { return s.start(m) })
		if err != nil {
			s.finish(m.request, nil, err)
		}

		return
	}

	// The two that change the server, which therefore run before what follows.
	var result any

	err := s.recovered(func() (err error) {
		if m.Method == "initialize" {
			result, err = s.initialize(m.Params)
			return err
		}

		s.shutdown = true

		return nil
	})
	s.respond(m.ID, result, err)
}

type epochKey struct{}

// epochOf returns what ends with the first change that follows the request of ctx.
func epochOf(ctx context.Context) context.Context {
	epoch, _ := ctx.Value(epochKey{}).(context.Context)
	return epoch
}

// start answers the request m on a goroutine of its own, from the text as it
// is now.
func (s *server) start(m message) error {
	if s.nav != nil {
		apart, ok := s.apartFromPackages(m)
		if ok {
			s.answerApart(m.request, apart)
			return nil
		}
	}

	answer, ok := methods[m.Method]
	if !ok {
		return rpcError{Code: codeMethodNotFound, Message: "unsupported method " + m.Method}
	}

	if s.nav == nil {
		return rpcError{Code: codeNotInitialized, Message: "not initialized"}
	}

	r := m.request
	if r.ctx.Err() != nil {
		return nil // answered when it was cancelled
	}

	snap, err := s.nav.Snapshot()
	if err != nil {
		return err
	}

	// Taken in message order: a handler that asked for it later could get that of an edit sent after it.
	epoch := s.diagnosis.current()

	// Those that run analyzers, and those an edit overtakes.
	ctx, done, changed := context.WithValue(r.ctx, epochKey{}, epoch), func() {}, 0

	switch m.Method {
	case "textDocument/diagnostic":
		ctx, done = whileUnchanged(ctx, epoch)
		changed = codeServerCancelled
	case "textDocument/codeAction", "codeAction/resolve":
		ctx, done = whileUnchanged(ctx, epoch)
		changed = codeContentModified
	}

	if overtaken[m.Method] {
		ctx, done = whileUnchanged(ctx, s.editionOf(m.Params))
		changed = codeContentModified
	}

	s.requests.Go(func() {
		defer done()

		var result any

		err := s.recovered(func() (err error) {
			defer snap.Release()

			result, err = answer(s, ctx, snap, m.Params)

			return err
		})
		if err != nil && ctx.Err() != nil && r.ctx.Err() == nil {
			err = rpcError{Code: changed, Message: "the text changed"}
		}

		s.finish(r, result, err)
	})

	return nil
}

// answerApart answers r with what answer returns, on a goroutine of its own.
func (s *server) answerApart(r *request, answer func(context.Context) (any, error)) {
	if r.ctx.Err() != nil {
		return // answered when it was cancelled
	}

	s.requests.Go(func() {
		var result any

		err := s.recovered(func() (err error) {
			result, err = answer(r.ctx)
			return err
		})
		s.finish(r, result, err)
	})
}

// editionOf returns what ends when the document params name is edited or closed.
func (s *server) editionOf(params json.RawMessage) context.Context {
	var p documentParams

	err := json.Unmarshal(params, &p)
	if err != nil {
		return s.ctx // the handler says what is wrong
	}

	path, err := pathOf(p.TextDocument.URI)
	if err != nil {
		return s.ctx // as above
	}

	e, ok := s.editions[path]
	if !ok {
		e.ctx, e.end = context.WithCancel(s.ctx)
		s.editions[path] = e
	}

	return e.ctx
}

// overtake ends the requests for the text of the document at path as it was.
func (s *server) overtake(path string) {
	e, ok := s.editions[path]
	if ok {
		e.end()
		delete(s.editions, path)
	}
}

// whileUnchanged returns ctx, ended with epoch as well. Analyzing takes long
// enough that a change must not wait for it.
func whileUnchanged(ctx, epoch context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(epoch, cancel)

	return ctx, func() {
		stop()
		cancel()
	}
}

func (s *server) notified(m message) error {
	if s.nav == nil {
		return nil // the protocol has these dropped before initialize
	}

	switch m.Method {
	case "initialized":
		s.initialized()
		return nil
	case "workspace/didChangeWatchedFiles":
		return s.filesChanged(m.Params)
	case "workspace/didChangeWorkspaceFolders":
		return s.foldersChanged(m.Params)
	case "workspace/didChangeConfiguration":
		return s.configurationChanged(m.Params)
	case "textDocument/didOpen", "textDocument/didChange", "textDocument/didSave", "textDocument/didClose":
		return s.documentChanged(m)
	}

	return nil
}

func (s *server) initialized() {
	if s.clientWatches {
		// The patterns are relative to the folders, so they outlast changes to them.
		var files []map[string]any
		for _, pattern := range []string{"**/*.go", "**/go.mod", "**/go.sum", "**/go.work"} {
			files = append(files, map[string]any{"globPattern": pattern})
		}

		// A folder that is moved or removed may be all that is reported. Only its
		// creation and deletion: changes would be reported for every file.
		folders := []map[string]any{{"globPattern": "**/*", "kind": watchCreate | watchDelete}}

		s.register(watching("watched-files", files), watching("watched-folders", folders))
	}

	s.follow()

	if s.configurable {
		s.configure()
	}

	if s.publishes {
		s.diagnosis.change(s.ctx, time.Time{}, s.folders...) // the folders, to report what is in them, at once
		s.background.Go(s.diagnoseChanges)
		s.background.Go(s.checkModules)
		s.background.Go(s.checkModuleFiles)
	}

	if len(s.folders) > 0 {
		s.prepare()
	}
}

// The WatchKinds of a file system watcher.
const (
	watchCreate = 1
	watchDelete = 4
)

const watchedFiles = "workspace/didChangeWatchedFiles"

// watching is the registration of watchers under id.
func watching(id string, watchers []map[string]any) map[string]any {
	return map[string]any{"id": id, "method": watchedFiles, "registerOptions": map[string]any{"watchers": watchers}}
}

// register asks the client to tell of the files of registrations.
func (s *server) register(registrations ...map[string]any) {
	s.expect(s.ask("client/registerCapability", map[string]any{"registrations": registrations}))
}

func (s *server) unregister(id string) {
	s.expect(s.ask("client/unregisterCapability", map[string]any{
		"unregisterations": []map[string]any{{"id": id, "method": watchedFiles}}, // as the protocol spells it
	}))
}

// expect logs the refusal of what the client was asked.
func (s *server) expect(wait func(result any) error) {
	s.background.Go(func() {
		err := wait(nil)
		if err != nil {
			s.logger.Warn("the client does not watch files", "err", err)
		}
	})
}

const debounce = 200 * time.Millisecond

// follow sees to it that changes on disk are reported for the folders as they
// are now: by the client where it can, and else by watching them.
func (s *server) follow() {
	s.unwatch()

	ctx, cancel := context.WithCancel(s.ctx)
	s.unwatch = cancel

	if s.aboveID != "" {
		s.unregister(s.aboveID)
		s.aboveID = ""
	}

	if !s.clientWatches {
		for _, folder := range s.folders {
			w, err := watch.NewWatcher(folder, debounce, s.logger)
			s.run(ctx, w, err)
		}
	}

	above := moduleFilesAbove(s.folders)

	switch {
	case len(above) == 0:
	case s.clientWatches && s.relativePatterns:
		var watchers []map[string]any
		for _, a := range above {
			watchers = append(watchers, map[string]any{"globPattern": map[string]any{"baseUri": uriOf(a.dir), "pattern": a.pattern}})
		}

		s.registrations++
		s.aboveID = fmt.Sprintf("above-%d", s.registrations)
		s.register(watching(s.aboveID, watchers))
	default:
		var dirs []string
		for _, a := range above {
			dirs = append(dirs, a.dir)
		}

		w, err := watch.NewModuleFileWatcher(dirs, debounce, s.logger)
		s.run(ctx, w, err)
	}
}

// filesIn is the files matching pattern in dir.
type filesIn struct{ dir, pattern string }

// moduleFilesAbove returns where the module files that hold for folders but lie
// outside them are.
func moduleFilesAbove(folders []string) []filesIn {
	var out []filesIn

	for _, folder := range folders {
		for _, f := range []struct{ file, pattern string }{
			{analysis.GoModFile(folder), "{go.mod,go.sum}"},
			{analysis.GoWorkFile(folder), "{go.work,go.work.sum}"},
		} {
			if f.file == "" || filepath.Dir(f.file) == folder {
				continue
			}

			found := filesIn{filepath.Dir(f.file), f.pattern}
			if !slices.Contains(out, found) {
				out = append(out, found)
			}
		}
	}

	return out
}

// run takes in what w reports until ctx ends, or logs why there is no w.
func (s *server) run(ctx context.Context, w *watch.Watcher, err error) {
	if err != nil {
		s.logger.Warn("cannot watch", "err", err)
		return
	}

	batches := make(chan []watch.ChangeEvent)

	s.background.Go(func() {
		defer close(batches)

		err := w.Run(ctx, batches)
		if err != nil && ctx.Err() == nil {
			s.logger.Error("watching ended", "err", err)
		}

		_ = w.Close()
	})
	s.background.Go(func() { s.apply(batches) })
}

func (s *server) apply(batches <-chan []watch.ChangeEvent) {
	for events := range batches {
		paths := make([]string, len(events))
		for i, ev := range events {
			paths[i] = ev.Path
		}

		err := s.recovered(func() error { return s.changed(paths) })
		if err != nil {
			s.logger.Error("taking in changed files failed", "err", err)
		}
	}
}

// prepare loads the folders' modules ahead of the first request.
func (s *server) prepare() {
	done := func() {}
	if s.nav.Loading != nil {
		done = s.nav.Loading()
	}

	s.background.Go(func() {
		defer done()

		err := s.recovered(s.nav.Prepare)
		if err != nil {
			s.logger.Error("loading failed", "err", err)
		}
	})
}

// loading shows the client that modules are being loaded, until done is called
// for this and every other load.
func (s *server) loading() (done func()) {
	s.loadMu.Lock()
	defer s.loadMu.Unlock()

	if s.loads == 0 {
		loaded := make(chan struct{})
		s.loaded = loaded
		s.shown++
		token := s.shown
		s.background.Go(func() { s.showProgress(token, loaded) })
	}

	s.loads++

	return func() {
		s.loadMu.Lock()
		defer s.loadMu.Unlock()

		s.loads--
		if s.loads == 0 {
			close(s.loaded)
		}
	}
}

func (s *server) showProgress(token int, loaded <-chan struct{}) {
	err := s.ask("window/workDoneProgress/create", map[string]any{"token": token})(nil)
	if err != nil {
		s.logger.Debug("no progress", "err", err)
		return
	}

	s.notify("$/progress", map[string]any{"token": token, "value": map[string]any{"kind": "begin", "title": "Loading packages"}})

	select {
	case <-loaded:
	case <-s.ctx.Done():
	}

	s.notify("$/progress", map[string]any{"token": token, "value": map[string]any{"kind": "end"}})
}

func (s *server) filesChanged(params json.RawMessage) error {
	var p struct {
		Changes []struct {
			URI string `json:"uri"`
		} `json:"changes"`
	}

	err := json.Unmarshal(params, &p)
	if err != nil {
		return fmt.Errorf("params: %w", err)
	}

	var paths []string

	for _, c := range p.Changes {
		path, err := pathOf(c.URI)
		if err == nil { // others are not on disk
			paths = append(paths, path)
		}
	}

	return s.changed(paths)
}

// changed takes in what changed on disk.
func (s *server) changed(paths []string) error {
	// Files of other kinds come and go all the time, and must not end the work.
	paths = s.nav.Concerns(paths)
	if len(paths) == 0 {
		return nil
	}

	// A watcher may tell of a write that was read already, which overtakes nothing.
	if altered := s.nav.Altered(paths); len(altered) > 0 {
		arrived := time.Now()

		s.diagnosis.change(s.ctx, arrived, altered...)
		defer s.diagnosis.change(s.ctx, arrived, altered...)
	}

	defer s.moduleDocs.recheck(s.ctx)

	s.refactorer.changed(paths...)

	return s.nav.Changed(paths)
}

type workspaceFolder struct {
	URI string `json:"uri"`
}

// folderPaths returns the paths of the folders that are on disk.
func folderPaths(folders []workspaceFolder) []string {
	var paths []string

	for _, f := range folders {
		path, err := pathOf(f.URI)
		if err == nil {
			paths = append(paths, filepath.Clean(path))
		}
	}

	return paths
}

func (s *server) foldersChanged(params json.RawMessage) error {
	var p struct {
		Event struct {
			Added   []workspaceFolder `json:"added"`
			Removed []workspaceFolder `json:"removed"`
		} `json:"event"`
	}

	err := json.Unmarshal(params, &p)
	if err != nil {
		return fmt.Errorf("params: %w", err)
	}

	removed := folderPaths(p.Event.Removed)
	folders := slices.DeleteFunc(s.folders, func(f string) bool { return slices.Contains(removed, f) })
	s.useFolders(append(folders, folderPaths(p.Event.Added)...))

	return nil
}

// useFolders serves folders from now on.
func (s *server) useFolders(folders []string) {
	s.folders = folders
	arrived := time.Now()

	s.diagnosis.change(s.ctx, arrived, folders...)
	s.refactorer.changed(folders...)
	s.nav.SetFolders(folders...)
	s.diagnosis.change(s.ctx, arrived, folders...)
	s.follow()

	s.prepare()
}

type contentChange struct {
	Text string `json:"text"`
}

// documentChanged follows the text of an open document, which each change
// brings in full.
func (s *server) documentChanged(m message) error {
	var p struct {
		TextDocument struct {
			URI     string `json:"uri"`
			Text    string `json:"text"` // set by didOpen
			Version int    `json:"version"`
		} `json:"textDocument"`
		ContentChanges []contentChange `json:"contentChanges"`
	}

	err := json.Unmarshal(m.Params, &p)
	if err != nil {
		return fmt.Errorf("params: %w", err)
	}

	path, err := pathOf(p.TextDocument.URI)
	if err != nil {
		return nil // a document that is no file is in no package
	}

	if analysis.IsModuleFile(path) && m.Method != "textDocument/didSave" {
		s.moduleFileChanged(m.Method, path, p.TextDocument.Text, p.TextDocument.Version, p.ContentChanges)

		if m.Method == "textDocument/didOpen" {
			s.serveAround(path)
		}

		return nil
	}

	d := s.diagnosis

	switch {
	case m.Method == "textDocument/didSave":
		s.moduleDocs.recheck(s.ctx)
		d.saved(moduleRoot(path))
	case m.Method == "textDocument/didClose":
		arrived := time.Now()

		d.change(s.ctx, arrived, path)
		s.overtake(path)
		s.nav.Close(path)
		s.closed(path)
		d.change(s.ctx, arrived, path)
	case m.Method == "textDocument/didOpen":
		s.edit(path, []byte(p.TextDocument.Text), p.TextDocument.Version)

		s.serveAround(path)
	case len(p.ContentChanges) > 0:
		s.edit(path, []byte(p.ContentChanges[len(p.ContentChanges)-1].Text), p.TextDocument.Version)
	}

	return nil
}

// serveAround serves the module around the file at path, which is opened, if
// there is no folder to say what to serve.
func (s *server) serveAround(path string) {
	if len(s.folders) == 0 {
		s.clientWatches = false // it was asked about its own folders only
		s.useFolders([]string{moduleRoot(path)})
	}
}

// edit takes in the text of the open document at path.
func (s *server) edit(path string, text []byte, version int) {
	arrived := time.Now()

	s.diagnosis.change(s.ctx, arrived, path)
	s.overtake(path)
	s.nav.Edit(path, text)
	// Only now, so that no work on the text before passes for this version's.
	s.diagnosis.opened(path, version)
	s.diagnosis.change(s.ctx, arrived, path)
}

// closed takes back what was found in the document at path besides its compile errors.
func (s *server) closed(path string) {
	d := s.diagnosis

	d.mu.Lock()
	defer d.mu.Unlock()

	delete(d.open, path)

	if s.publishes {
		// The compile errors stay until the text on disk has been looked at.
		items := append([]diagnostic{}, d.shown[path]...)
		s.notify("textDocument/publishDiagnostics", map[string]any{"uri": uriOf(path), "diagnostics": items})
	}
}

// moduleRoot returns the folder of the module around the file at path, or else
// the file's.
func moduleRoot(path string) string {
	mod := analysis.GoModFile(filepath.Dir(path))
	if mod == "" {
		return filepath.Dir(path)
	}

	return filepath.Dir(mod)
}

func (s *server) initialize(params json.RawMessage) (any, error) {
	var p struct {
		RootURI          string            `json:"rootUri"`
		WorkspaceFolders []workspaceFolder `json:"workspaceFolders"`
		Options          *hintSettings     `json:"initializationOptions"`
		Capabilities     struct {
			Experimental struct {
				InteractiveResolve struct {
					InputTypes []string `json:"inputTypes"`
				} `json:"interactiveResolve"`
			} `json:"experimental"`
			TextDocument struct {
				PublishDiagnostics *struct {
					RelatedInformation bool `json:"relatedInformation"`
				} `json:"publishDiagnostics"`
				Hover struct {
					ContentFormat []string `json:"contentFormat"`
				} `json:"hover"`
				Completion struct {
					CompletionItem struct {
						SnippetSupport       bool     `json:"snippetSupport"`
						InsertReplaceSupport bool     `json:"insertReplaceSupport"`
						DocumentationFormat  []string `json:"documentationFormat"`
					} `json:"completionItem"`
				} `json:"completion"`
				CodeAction struct {
					ResolveSupport struct {
						Properties []string `json:"properties"`
					} `json:"resolveSupport"`
					DisabledSupport bool `json:"disabledSupport"`
				} `json:"codeAction"`
				DocumentSymbol struct {
					Hierarchical bool `json:"hierarchicalDocumentSymbolSupport"`
				} `json:"documentSymbol"`
				FoldingRange struct {
					LineFoldingOnly bool `json:"lineFoldingOnly"`
				} `json:"foldingRange"`
				SignatureHelp struct {
					SignatureInformation struct {
						DocumentationFormat []string `json:"documentationFormat"`
					} `json:"signatureInformation"`
				} `json:"signatureHelp"`
				SemanticTokens struct {
					TokenTypes     []string `json:"tokenTypes"`
					TokenModifiers []string `json:"tokenModifiers"`
				} `json:"semanticTokens"`
			} `json:"textDocument"`
			General struct {
				PositionEncodings []encoding `json:"positionEncodings"`
			} `json:"general"`
			Window struct {
				WorkDoneProgress bool `json:"workDoneProgress"`
			} `json:"window"`
			Workspace struct {
				ApplyEdit     bool `json:"applyEdit"`
				Configuration bool `json:"configuration"`
				InlayHint     struct {
					RefreshSupport bool `json:"refreshSupport"`
				} `json:"inlayHint"`
				WorkspaceEdit struct {
					DocumentChanges    bool     `json:"documentChanges"`
					ResourceOperations []string `json:"resourceOperations"`
				} `json:"workspaceEdit"`
				DidChangeWatchedFiles struct {
					DynamicRegistration    bool `json:"dynamicRegistration"`
					RelativePatternSupport bool `json:"relativePatternSupport"`
				} `json:"didChangeWatchedFiles"`
			} `json:"workspace"`
		} `json:"capabilities"`
	}

	err := json.Unmarshal(params, &p)
	if err != nil {
		return nil, rpcError{Code: codeInvalidParams, Message: err.Error()}
	}

	folders := p.WorkspaceFolders
	if len(folders) == 0 {
		folders = []workspaceFolder{{URI: p.RootURI}}
	}

	s.markdown = slices.Contains(p.Capabilities.TextDocument.Hover.ContentFormat, "markdown")
	s.nestedSymbols = p.Capabilities.TextDocument.DocumentSymbol.Hierarchical
	publishing := p.Capabilities.TextDocument.PublishDiagnostics
	s.publishes = publishing != nil
	s.relates = s.publishes && publishing.RelatedInformation

	item := p.Capabilities.TextDocument.Completion.CompletionItem
	s.completions = completionSupport{
		snippets:      item.SnippetSupport,
		insertReplace: item.InsertReplaceSupport,
		markdown:      slices.Contains(item.DocumentationFormat, "markdown"),
	}
	s.foldsLines = p.Capabilities.TextDocument.FoldingRange.LineFoldingOnly
	s.signatureMarkdown = slices.Contains(p.Capabilities.TextDocument.SignatureHelp.SignatureInformation.DocumentationFormat, "markdown")
	tokens := p.Capabilities.TextDocument.SemanticTokens
	s.semanticSupport = supportedTokens(tokens.TokenTypes, tokens.TokenModifiers)
	s.configurable = p.Capabilities.Workspace.Configuration
	s.refreshesHints = p.Capabilities.Workspace.InlayHint.RefreshSupport

	if p.Options != nil {
		s.initialHints = p.Options.Hints
	}

	s.useHints(nil)

	s.folders = folderPaths(folders)
	s.nav = navigation.New(s.logger, s.folders...)
	// The client's patterns are relative to its folders, so without any it watches nothing.
	s.clientWatches = p.Capabilities.Workspace.DidChangeWatchedFiles.DynamicRegistration && len(s.folders) > 0

	s.relativePatterns = p.Capabilities.Workspace.DidChangeWatchedFiles.RelativePatternSupport
	s.documentChanges = p.Capabilities.Workspace.WorkspaceEdit.DocumentChanges
	s.resolvesActions = slices.Contains(p.Capabilities.TextDocument.CodeAction.ResolveSupport.Properties, "edit")
	s.disablesActions = p.Capabilities.TextDocument.CodeAction.DisabledSupport
	s.appliesEdits = p.Capabilities.Workspace.ApplyEdit
	inputs := p.Capabilities.Experimental.InteractiveResolve.InputTypes
	s.prompts = s.appliesEdits && slices.Contains(inputs, "string") && slices.Contains(inputs, "enum")
	operations := p.Capabilities.Workspace.WorkspaceEdit.ResourceOperations
	s.createsFiles = slices.Contains(operations, "create")
	s.deletesFiles = slices.Contains(operations, "delete")
	s.renamesFiles = slices.Contains(operations, "rename")

	if p.Capabilities.Window.WorkDoneProgress {
		s.nav.Loading = s.loading
	}

	if slices.Contains(p.Capabilities.General.PositionEncodings, utf8Encoding) {
		s.encoding = utf8Encoding
	}

	kinds := []string{quickFix, sourceFixAll, organizeImports, refactorExtract, refactorInline, refactorRewrite, sourceAddTest}
	if s.appliesEdits {
		kinds = append(kinds, tidyKind)
	}

	if s.prompts {
		kinds = append(kinds, refactorMove)
	}

	capabilities := map[string]any{
		"positionEncoding":        s.encoding,
		"textDocumentSync":        map[string]any{"openClose": true, "change": fullSync, "save": true},
		"completionProvider":      map[string]any{"triggerCharacters": []string{"."}, "resolveProvider": true},
		"definitionProvider":      true,
		"typeDefinitionProvider":  true,
		"hoverProvider":           true,
		"referencesProvider":      true,
		"documentSymbolProvider":  true,
		"implementationProvider":  true,
		"callHierarchyProvider":   true,
		"typeHierarchyProvider":   true,
		"workspaceSymbolProvider": true,

		"documentHighlightProvider": true,
		"documentLinkProvider":      map[string]any{},
		"foldingRangeProvider":      true,
		"inlayHintProvider":         true,
		"selectionRangeProvider":    true,
		"signatureHelpProvider":     map[string]any{"triggerCharacters": []string{"(", ","}},
		"semanticTokensProvider": map[string]any{
			"legend": map[string]any{"tokenTypes": navigation.TokenKinds, "tokenModifiers": navigation.TokenModifiers},
			"full":   true,
			"range":  true,
		},

		"renameProvider":                  map[string]any{"prepareProvider": true},
		"documentFormattingProvider":      true,
		"documentRangeFormattingProvider": true,
		"codeActionProvider":              map[string]any{"codeActionKinds": kinds, "resolveProvider": s.resolvesActions},

		"workspace": map[string]any{
			"workspaceFolders": map[string]any{"supported": true, "changeNotifications": true},
		},
	}

	if s.appliesEdits {
		commands := []string{tidyCommand, addRequirementCommand}
		if s.prompts {
			commands = append(commands, moveSymbolCommand, implementInterfaceCommand)
		}

		capabilities["executeCommandProvider"] = map[string]any{"commands": commands}
	}

	if s.prompts {
		capabilities["experimental"] = map[string]any{"interactiveResolveProvider": map[string]any{"kinds": []string{"command"}}}
	}

	// A client that takes pushes and pulls too shows each diagnostic twice.
	if !s.publishes {
		capabilities["diagnosticProvider"] = map[string]any{"interFileDependencies": true, "workspaceDiagnostics": false}
	}

	return map[string]any{"serverInfo": map[string]any{"name": "gorefactor-lsp"}, "capabilities": capabilities}, nil
}

// place is where a request points: a file and a byte offset into it.
func (s *server) place(snap *navigation.Snapshot, uri string, p position) (path string, offset int, err error) {
	path, err = pathOf(uri)
	if err != nil {
		return "", 0, rpcError{Code: codeInvalidParams, Message: err.Error()}
	}

	content, err := snap.ReadFile(path)
	if err != nil {
		return "", 0, fmt.Errorf("read the file asked about: %w", err)
	}

	offset, err = s.encoding.offset(content, p)

	return path, offset, err
}

type positionParams struct {
	TextDocument struct {
		URI string `json:"uri"`
	} `json:"textDocument"`
	Position position `json:"position"`
	Context  struct {
		IncludeDeclaration bool `json:"includeDeclaration"`
	} `json:"context"`
}

func (s *server) definition(ctx context.Context, snap *navigation.Snapshot, params json.RawMessage) (any, error) {
	return s.declarations(ctx, snap, params, (*navigation.Snapshot).Definition)
}

func (s *server) typeDefinition(ctx context.Context, snap *navigation.Snapshot, params json.RawMessage) (any, error) {
	return s.declarations(ctx, snap, params, (*navigation.Snapshot).TypeDefinition)
}

// lookup finds declarations from a place in a file.
type lookup func(snap *navigation.Snapshot, ctx context.Context, path string, offset int) ([]navigation.Location, error)

func (s *server) declarations(ctx context.Context, snap *navigation.Snapshot, params json.RawMessage, find lookup) (any, error) {
	var p positionParams

	err := json.Unmarshal(params, &p)
	if err != nil {
		return nil, rpcError{Code: codeInvalidParams, Message: err.Error()}
	}

	path, offset, err := s.place(snap, p.TextDocument.URI, p.Position)
	if err != nil {
		return nil, err
	}

	found, err := find(snap, ctx, path, offset)
	if errors.Is(err, navigation.ErrNoIdentifier) {
		return []location{}, nil
	}

	if err != nil {
		return nil, err
	}

	return s.locations(snap, found)
}

func (s *server) references(ctx context.Context, snap *navigation.Snapshot, params json.RawMessage) (any, error) {
	var p positionParams

	err := json.Unmarshal(params, &p)
	if err != nil {
		return nil, rpcError{Code: codeInvalidParams, Message: err.Error()}
	}

	path, offset, err := s.place(snap, p.TextDocument.URI, p.Position)
	if err != nil {
		return nil, err
	}

	refs, err := snap.References(ctx, path, offset)
	if errors.Is(err, navigation.ErrNoIdentifier) {
		return []location{}, nil
	}

	if err != nil {
		return nil, err
	}

	found := refs.Uses
	if p.Context.IncludeDeclaration {
		found = slices.Concat(refs.Declarations, refs.Uses)
	}

	return s.locations(snap, found)
}
