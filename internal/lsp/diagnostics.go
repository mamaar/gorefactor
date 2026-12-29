package lsp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"path/filepath"
	"reflect"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mamaar/gorefactor/pkg/analyzers"
	"github.com/mamaar/gorefactor/pkg/analyzers/module"
	"github.com/mamaar/gorefactor/pkg/navigation"
	"github.com/mamaar/gorefactor/pkg/refactor"
)

// settle is how long after the last change diagnostics are worked out.
const settle = 200 * time.Millisecond

// idle is how long after the last change the files that are not open are looked
// at: a request waits for the package being checked, which typing should not run into.
const idle = time.Second

// checkingUnopened is called before the unopened files of a package are looked
// at, for tests to hold the server there.
var checkingUnopened = func(dir string) {}

// analyzedModule is called once the findings of a module are in, for tests.
var analyzedModule = func() {}

const unnecessaryTag = 1

type diagnostic struct {
	Range    span                `json:"range"`
	Severity navigation.Severity `json:"severity"`
	Source   string              `json:"source"`
	Message  string              `json:"message"`
	Tags     []int               `json:"tags,omitempty"`
	Related  []relatedLocation   `json:"relatedInformation,omitempty"`
}

type relatedLocation struct {
	Location location `json:"location"`
	Message  string   `json:"message"`
}

func (d diagnostic) String() string {
	return fmt.Sprintf("%d:%d-%d:%d %d %s: %s", d.Range.Start.Line, d.Range.Start.Character,
		d.Range.End.Line, d.Range.End.Character, d.Severity, d.Source, d.Message)
}

type report struct {
	Kind  string       `json:"kind"`
	Items []diagnostic `json:"items"`
}

// saved is what the module analyzers found in a file, which holds for text only.
type saved struct {
	text  string
	found []navigation.Diagnostic
	fixes []navigation.Fix
}

// diagnosis is what the server knows of the diagnostics to work out. It is safe
// for concurrent use.
type diagnosis struct {
	mu sync.Mutex
	// epoch ends with the next change, and with it what is worked out from the
	// text as it was.
	epoch context.Context
	end   context.CancelFunc
	open  map[string]int // the versions of the open documents
	// shown holds the compile errors the client has of each file that has some.
	shown   map[string][]diagnostic
	changed map[string]bool // directories with changes not yet diagnosed
	all     bool            // or anything may have changed
	// reanalyzed holds the directories of open documents whose module findings
	// are new, the text being as it was.
	reanalyzed map[string]bool
	arrived    time.Time // when the last change did
	modules    map[string]saved
	toCheck    map[string]bool // roots of modules with a saved file

	checking     string             // the root of the module under analysis
	stopChecking context.CancelFunc // ends that analysis

	wake  chan struct{}
	saves chan struct{}
}

func newDiagnosis(ctx context.Context) *diagnosis {
	d := &diagnosis{
		open:    make(map[string]int),
		shown:   make(map[string][]diagnostic),
		changed: make(map[string]bool),

		reanalyzed: make(map[string]bool),
		modules:    make(map[string]saved),
		toCheck:    make(map[string]bool),
		wake:       make(chan struct{}, 1),
		saves:      make(chan struct{}, 1),
	}
	d.epoch, d.end = context.WithCancel(ctx)

	return d
}

func signal(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

func (d *diagnosis) versions() map[string]int {
	d.mu.Lock()
	defer d.mu.Unlock()

	return maps.Clone(d.open)
}

func (d *diagnosis) opened(path string, version int) {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.open[path] = version
}

// keep records items as what the client has of the file at path. d.mu must be held.
func (d *diagnosis) keep(path string, items []diagnostic) {
	if len(items) == 0 {
		delete(d.shown, path)
		return
	}

	d.shown[path] = items
}

// filesShown returns the files the client has compile errors of.
func (d *diagnosis) filesShown() []string {
	d.mu.Lock()
	defer d.mu.Unlock()

	return slices.Collect(maps.Keys(d.shown))
}

// change ends the work on the text as it is, for a change to the files or
// folders at paths that arrived then. It is called before the navigator takes
// the change, which waits for that work, and after, as work may have begun on
// the text before it.
func (d *diagnosis) change(ctx context.Context, arrived time.Time, paths ...string) {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.restart(ctx, arrived)

	for _, path := range paths {
		if strings.HasSuffix(path, ".go") {
			d.changed[filepath.Dir(path)] = true
		} else {
			d.all = true // a module file or a folder
		}
	}

	signal(d.wake)
}

// changeAll is change for one that may reach anything, as of the folders served.
func (d *diagnosis) changeAll(ctx context.Context, arrived time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.restart(ctx, arrived)
	d.all = true

	signal(d.wake)
}

// restart ends the epoch for a change that arrived then. d.mu must be held.
func (d *diagnosis) restart(ctx context.Context, arrived time.Time) {
	d.end()
	d.epoch, d.end = context.WithCancel(ctx)

	// The work a change cuts short must not bring the time of an earlier one back.
	if arrived.After(d.arrived) {
		d.arrived = arrived
	}
}

// saved queues the module at root to be analyzed, ending an analysis of it
// under way, which read the files as they were.
func (d *diagnosis) saved(root string) {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.toCheck[root] = true
	if d.checking == root {
		d.stopChecking()
	}

	signal(d.saves)
}

// analyzing returns the context of an analysis of the module at root, which a
// save in it ends.
func (d *diagnosis) analyzing(ctx context.Context, root string) (context.Context, context.CancelFunc) {
	d.mu.Lock()
	defer d.mu.Unlock()

	ctx, cancel := context.WithCancel(ctx)
	d.checking, d.stopChecking = root, cancel

	return ctx, cancel
}

// due returns how long it is until there has been no change for quiet. The wait
// for the work that the last one cut short counts.
func (d *diagnosis) due(quiet time.Duration) time.Duration {
	d.mu.Lock()
	defer d.mu.Unlock()

	return time.Until(d.arrived.Add(quiet))
}

// current ends with the next change.
func (d *diagnosis) current() context.Context {
	d.mu.Lock()
	defer d.mu.Unlock()

	return d.epoch
}

// findingsOfModule returns what the module analyzers found in the file at path,
// if content is what they read.
func (d *diagnosis) findingsOfModule(path string, content []byte) []navigation.Diagnostic {
	d.mu.Lock()
	defer d.mu.Unlock()

	s := d.modules[path]
	if s.text != string(content) {
		return nil
	}

	return s.found
}

// fixesOfModule returns the fixes of the module analyzers for the findings in
// the file at path that wanted accepts, if content is what they read.
func (d *diagnosis) fixesOfModule(path string, content []byte, wanted func(navigation.Diagnostic) bool) []navigation.Fix {
	d.mu.Lock()
	defer d.mu.Unlock()

	s := d.modules[path]
	if s.text != string(content) {
		return nil
	}

	return slices.DeleteFunc(slices.Clone(s.fixes), func(f navigation.Fix) bool { return !wanted(f.Finding) })
}

// converted renders the diagnostics of the file whose text is content.
func (s *server) converted(snap *navigation.Snapshot, content []byte, found []navigation.Diagnostic) []diagnostic {
	out := make([]diagnostic, 0, len(found))

	for _, f := range found {
		if f.End > len(content) {
			continue // the file changed on disk without notice
		}

		d := diagnostic{Range: s.span(content, f.Location), Severity: f.Severity, Source: f.Source, Message: f.Message}
		if f.Unnecessary {
			d.Tags = []int{unnecessaryTag}
		}

		if s.relates {
			d.Related = s.related(snap, f.Related)
		}

		out = append(out, d)
	}

	return out
}

// related renders the places of of, but for those that cannot be read.
func (s *server) related(snap *navigation.Snapshot, of []navigation.Related) []relatedLocation {
	var out []relatedLocation

	for _, r := range of {
		content, err := snap.Text(r.Path)
		if err != nil || r.End > len(content) {
			continue
		}

		out = append(out, relatedLocation{location{uriOf(r.Path), s.span(content, r.Location)}, r.Message})
	}

	return out
}

// ofCompiler returns those of items that the compiler reports.
func ofCompiler(items []diagnostic) []diagnostic {
	return slices.DeleteFunc(slices.Clone(items), func(d diagnostic) bool {
		return d.Source != navigation.SourceCompiler && d.Source != navigation.SourceSyntax
	})
}

// publish sends the diagnostics of the open document at path, unless ctx, the
// epoch they are of, has ended.
func (s *server) publish(
	ctx context.Context, snap *navigation.Snapshot, path string, content []byte, found []navigation.Diagnostic,
) {
	d := s.diagnosis
	found = slices.Concat(found, d.findingsOfModule(path, content))
	items := s.converted(snap, content, found)

	d.mu.Lock()
	defer d.mu.Unlock()

	version, open := d.open[path]
	if open && ctx.Err() == nil {
		s.notify("textDocument/publishDiagnostics", map[string]any{"uri": uriOf(path), "version": version, "diagnostics": items})
		d.keep(path, ofCompiler(items))
	}
}

// publishUnopened sends the compile errors of the file at path, if it is not
// open and they differ from what the client has.
func (s *server) publishUnopened(ctx context.Context, path string, items []diagnostic) {
	d := s.diagnosis

	d.mu.Lock()
	defer d.mu.Unlock()

	_, open := d.open[path]
	had := d.shown[path]

	if open || ctx.Err() != nil || len(items) == 0 && len(had) == 0 || reflect.DeepEqual(items, had) {
		return
	}

	s.notify("textDocument/publishDiagnostics", map[string]any{"uri": uriOf(path), "diagnostics": items})
	d.keep(path, items)
}

// diagnoseChanges publishes the diagnostics that changes reach, once no change
// has come for a while: those of the open documents, and then the compile errors
// of the other files.
func (s *server) diagnoseChanges() {
	d := s.diagnosis
	todo := make(map[string]bool) // packages with unopened files to report

	for {
		select {
		case <-d.wake:
		case <-s.ctx.Done():
			return
		}

		quiet := time.NewTimer(d.due(settle))

		for waiting := true; waiting; {
			select {
			case <-d.wake:
				quiet.Reset(d.due(settle))
			case <-quiet.C:
				waiting = false
			case <-s.ctx.Done():
				return
			}
		}

		d.mu.Lock()
		ctx, changed, anything := d.epoch, slices.Collect(maps.Keys(d.changed)), d.all
		reanalyzed := slices.Collect(maps.Keys(d.reanalyzed))
		paths := slices.Sorted(maps.Keys(d.open))
		clear(d.changed)
		clear(d.reanalyzed)
		d.all = false
		d.mu.Unlock()

		err := s.recovered(func() error { return s.diagnose(ctx, paths, changed, reanalyzed, anything, todo) })
		unloaded := errors.Is(err, errNoSnapshot)

		if ctx.Err() != nil || unloaded {
			// Cut short: the next round has these to do as well.
			d.mu.Lock()
			for _, dir := range changed {
				d.changed[dir] = true
			}

			for _, dir := range reanalyzed {
				d.reanalyzed[dir] = true
			}

			// Without a snapshot it is not known what the changes reach.
			d.all = d.all || anything || unloaded
			d.mu.Unlock()
		}

		if ctx.Err() != nil {
			continue
		}

		if unloaded {
			s.logger.Error("diagnostics failed", "err", err)
			continue
		}

		if err != nil {
			s.logger.Error("diagnostics failed", "err", err)
		}

		select {
		case <-time.After(d.due(idle)):
		case <-d.wake:
			signal(d.wake) // for the next round

			continue
		case <-s.ctx.Done():
			return
		}

		err = s.recovered(func() error { return s.diagnoseUnopened(ctx, todo) })
		if err != nil && ctx.Err() == nil {
			s.logger.Error("diagnostics of unopened files failed", "err", err)
		}
	}
}

// diagnoseUnopened publishes the compile errors of the unopened files of the
// packages of todo, imports first, and takes out those it is done with. It
// stops for whatever waits to wake the server.
func (s *server) diagnoseUnopened(ctx context.Context, todo map[string]bool) error {
	var dirs []string

	err := s.under(ctx, func(snap *navigation.Snapshot) (err error) {
		dirs, err = snap.ImportOrder(slices.Collect(maps.Keys(todo)))
		return err
	})
	if err != nil {
		return err
	}

	var failures []error

	for _, dir := range dirs {
		if len(s.diagnosis.wake) > 0 {
			break
		}

		// One package that panics must not hide those after it.
		err := s.recovered(func() error {
			checkingUnopened(dir)
			return s.under(ctx, func(snap *navigation.Snapshot) error { return s.unopened(ctx, snap, dir) })
		})

		if ctx.Err() != nil {
			return ctx.Err()
		}

		if errors.Is(err, errNoSnapshot) {
			return err
		}

		failures = append(failures, err)

		delete(todo, dir)
	}

	return errors.Join(failures...)
}

// unopened publishes the compile errors of the unopened files in dir, and none
// for those that no longer have any.
func (s *server) unopened(ctx context.Context, snap *navigation.Snapshot, dir string) error {
	of := make(map[string][]navigation.Diagnostic)

	for _, path := range s.diagnosis.filesShown() {
		if filepath.Dir(path) == dir {
			of[path] = nil
		}
	}

	pkg, ok, err := snap.PackageIn(dir)
	if err != nil {
		return err
	}

	if ok {
		found, err := navigation.CompileErrors(ctx, pkg.View, pkg.Dir)
		if err != nil {
			return err
		}

		for _, f := range found {
			of[f.Path] = append(of[f.Path], f)
		}
	}

	for _, path := range slices.Sorted(maps.Keys(of)) {
		items := []diagnostic{}

		if len(of[path]) > 0 {
			content, err := snap.Text(path)
			if err != nil {
				return fmt.Errorf("read a file with errors: %w", err)
			}

			items = s.converted(snap, content, of[path])
		}

		s.publishUnopened(ctx, path, items)
	}

	return nil
}

// opened is an open document with a package, and its text.
type opened struct {
	path    string
	pkg     navigation.Package
	content []byte
	found   []navigation.Diagnostic
}

// errNoSnapshot reports that the modules could not be brought up to date.
var errNoSnapshot = errors.New("no snapshot")

// under runs f on a snapshot, unless ctx has ended.
func (s *server) under(ctx context.Context, f func(*navigation.Snapshot) error) error {
	snap, err := s.nav.Snapshot()
	if err != nil {
		return fmt.Errorf("%w: %w", errNoSnapshot, err)
	}
	defer snap.Release()

	err = ctx.Err()
	if err != nil {
		return err
	}

	return f(snap)
}

// diagnose publishes the compile errors of the documents at paths that changes
// in the directories of changed reach, those of the changed packages first, and
// then what the analyzers find. The navigator is let go between packages. It
// adds the directories the changes reach to todo.
func (s *server) diagnose(
	ctx context.Context, paths, changed, reanalyzed []string, anything bool, todo map[string]bool,
) error {
	var first, then []*opened

	err := s.under(ctx, func(snap *navigation.Snapshot) error {
		affected := snap.Affected(changed)

		for dir := range affected {
			todo[dir] = true
		}

		if anything {
			dirs, err := snap.PackageDirs()
			if err != nil {
				return err
			}

			for _, dir := range dirs {
				todo[dir] = true
			}

			for _, path := range s.diagnosis.filesShown() {
				todo[filepath.Dir(path)] = true
			}
		}

		for _, path := range paths {
			pkg, ok, err := snap.PackageOf(path)
			if err != nil {
				return err
			}

			if !ok {
				if anything || slices.Contains(changed, filepath.Dir(path)) {
					s.publish(ctx, snap, path, nil, nil)
				}

				continue
			}

			content, err := snap.ReadFile(path)
			if err != nil {
				return err
			}

			switch doc := (&opened{path: path, pkg: pkg, content: content}); {
			case slices.Contains(changed, pkg.Dir):
				first = append(first, doc)
			case anything || affected[pkg.Dir] || slices.Contains(reanalyzed, pkg.Dir):
				then = append(then, doc)
			}
		}

		return nil
	})
	if err != nil {
		return err
	}

	docs := slices.Concat(first, then)

	err = s.eachPackage(ctx, docs, func(snap *navigation.Snapshot, pkg navigation.Package, of []*opened) error {
		found, err := navigation.CompileErrors(ctx, pkg.View, pkg.Dir)
		if err != nil {
			return err
		}

		for _, doc := range of {
			doc.found = in(found, doc.path)
			s.publish(ctx, snap, doc.path, doc.content, doc.found)
		}

		return nil
	})
	if err != nil {
		return err
	}

	// One for the whole round, which ends with the text it is of.
	shared := analyzers.WithShared(analyzers.NewShared())

	var failures []error

	err = s.eachPackage(ctx, docs, func(snap *navigation.Snapshot, pkg navigation.Package, of []*opened) error {
		found, err := navigation.Findings(ctx, pkg.View, pkg.Dir, navigation.PackageAnalyzers, shared)
		if err != nil {
			failures = append(failures, err)
		}

		for _, doc := range of {
			more := in(found, doc.path)
			if len(more) > 0 {
				s.publish(ctx, snap, doc.path, doc.content, slices.Concat(doc.found, more))
			}
		}

		return nil
	})

	return errors.Join(append(failures, err)...)
}

// eachPackage calls f with each package of docs and its documents, in the order
// of the first of them, under a snapshot of its own.
func (s *server) eachPackage(
	ctx context.Context, docs []*opened, f func(*navigation.Snapshot, navigation.Package, []*opened) error,
) error {
	var order []navigation.Package

	of := make(map[navigation.Package][]*opened)

	for _, doc := range docs {
		if of[doc.pkg] == nil {
			order = append(order, doc.pkg)
		}

		of[doc.pkg] = append(of[doc.pkg], doc)
	}

	for _, pkg := range order {
		err := s.under(ctx, func(snap *navigation.Snapshot) error { return f(snap, pkg, of[pkg]) })
		if err != nil {
			return err
		}
	}

	return nil
}

// in returns those of found that are in the file at path.
func in(found []navigation.Diagnostic, path string) []navigation.Diagnostic {
	return slices.DeleteFunc(slices.Clone(found), func(d navigation.Diagnostic) bool { return d.Path != path })
}

// diagnostic answers textDocument/diagnostic.
func (s *server) diagnostic(ctx context.Context, snap *navigation.Snapshot, params json.RawMessage) (any, error) {
	var p positionParams

	err := json.Unmarshal(params, &p)
	if err != nil {
		return nil, rpcError{Code: codeInvalidParams, Message: err.Error()}
	}

	path, err := pathOf(p.TextDocument.URI)
	if err != nil {
		return nil, rpcError{Code: codeInvalidParams, Message: err.Error()}
	}

	pkg, ok, err := snap.PackageOf(path)
	if err != nil || !ok {
		return report{Kind: "full", Items: []diagnostic{}}, err
	}

	content, err := snap.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read the file asked about: %w", err)
	}

	errs, err := navigation.CompileErrors(ctx, pkg.View, pkg.Dir)
	if err != nil {
		return nil, err
	}

	findings, err := navigation.Findings(ctx, pkg.View, pkg.Dir, navigation.PackageAnalyzers)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	if err != nil {
		s.logger.Error("the answer lacks the findings of failed analyzers", "file", path, "err", err)
	}

	found := slices.Concat(in(errs, path), in(findings, path), s.diagnosis.findingsOfModule(path, content))

	return report{Kind: "full", Items: s.converted(snap, content, found)}, nil
}

// checkModules runs the module analyzers on the modules with saved files.
func (s *server) checkModules() {
	d := s.diagnosis

	for {
		select {
		case <-d.saves:
		case <-s.ctx.Done():
			return
		}

		d.mu.Lock()
		roots := slices.Sorted(maps.Keys(d.toCheck))
		clear(d.toCheck)
		d.mu.Unlock()

		for _, root := range roots {
			ctx, done := d.analyzing(s.ctx, root)
			err := s.recovered(func() error { return s.checkModule(ctx, root) })
			ended := ctx.Err() != nil

			done()

			if err != nil && !ended {
				s.logger.Warn("module analyzers failed", "module", root, "err", err)
			}
		}

		// The second workspace is larger than what the server holds on to.
		debug.FreeOSMemory()
	}
}

// checkModule runs the module analyzers on the module at root as saved, on a
// workspace of its own, which the refactoring engine needs, and dropped after.
func (s *server) checkModule(ctx context.Context, root string) error {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	engine := refactor.CreateEngineWithConfig(&refactor.EngineConfig{}, logger)

	ws, err := engine.LoadWorkspace(root)
	if err != nil {
		return fmt.Errorf("load: %w", err)
	}

	dirs := slices.DeleteFunc(engine.WorkspaceSet().Sources().Dirs(), func(dir string) bool { return !navigation.InModule(ws.RootPath, dir) })

	found, fixes, failures := moduleFindings(ctx, engine, dirs)

	files := make(map[string]saved)

	for path, content := range analyzers.FileContents(ws) {
		if slices.Contains(dirs, filepath.Dir(path)) {
			of := slices.DeleteFunc(slices.Clone(fixes), func(f navigation.Fix) bool { return f.Finding.Path != path })
			files[path] = saved{text: string(content), found: in(found, path), fixes: of}
		}
	}

	d := s.diagnosis

	d.mu.Lock()
	defer d.mu.Unlock()

	// A save that came meanwhile has these worked out anew.
	err = ctx.Err()
	if err != nil {
		return err
	}

	for path, f := range files {
		d.modules[path] = f

		if _, open := d.open[path]; open {
			d.reanalyzed[filepath.Dir(path)] = true // to be published
		}
	}

	signal(d.wake)
	analyzedModule()

	return failures
}

// moduleFindings returns what the module analyzers find in dirs and the fixes
// they suggest, nothing if one of dirs does not compile: uses go unseen there.
// The error joins those of the analyzers that failed.
func moduleFindings(
	ctx context.Context, engine *refactor.DefaultEngine, dirs []string,
) ([]navigation.Diagnostic, []navigation.Fix, error) {
	view := engine.WorkspaceSet().Primary()

	for _, dir := range dirs {
		errs, err := navigation.CompileErrors(ctx, view, dir)
		if err != nil || len(errs) > 0 {
			return nil, nil, err
		}
	}

	opts := []analyzers.Option{analyzers.WithModule(module.Of(engine)), analyzers.WithShared(analyzers.NewShared())}

	var (
		found    []navigation.Diagnostic
		fixes    []navigation.Fix
		failures []error
	)

	for _, dir := range dirs {
		of, err := navigation.Analyze(ctx, view, dir, navigation.ModuleAnalyzers, opts...)
		if err != nil {
			failures = append(failures, err)
		}

		if of != nil {
			found = append(found, of.Diagnostics...)
			fixes = append(fixes, of.Fixes(func(navigation.Diagnostic) bool { return true })...)
		}
	}

	return found, fixes, errors.Join(failures...)
}
