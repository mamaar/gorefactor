package lsp

import (
	"bufio"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"log/slog"
	"maps"
	"net/textproto"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/mamaar/gorefactor/pkg/navigation"
)

// comparison is a request both servers are sent at every identifier, or once
// per file.
type comparison struct {
	method string
	// places says where to ask, at every identifier when nil.
	places func(root string, files map[string]string) []comparedPlace
	// of is the request whose items method is about, where both servers have one.
	of string
	// answer reduces a result to strings that are equal when the servers agree.
	answer func(t *testing.T, root string, result json.RawMessage) []string
}

var comparisons = []comparison{
	{method: "textDocument/definition", answer: locationAnswer},
	{method: "textDocument/references", answer: locationAnswer},
	{method: "textDocument/hover", answer: signatureAnswer},
	{method: "textDocument/typeDefinition", answer: locationAnswer},
	{method: "textDocument/documentSymbol", places: wholeFiles, answer: symbolAnswer},
	{method: "textDocument/implementation", answer: locationAnswer},
	{method: "textDocument/prepareCallHierarchy", answer: callAnswer},
	{method: "callHierarchy/incomingCalls", of: "textDocument/prepareCallHierarchy", answer: callAnswer},
	{method: "callHierarchy/outgoingCalls", of: "textDocument/prepareCallHierarchy", answer: callAnswer},
	{method: "textDocument/documentHighlight", places: namesAndKeywords, answer: highlightAnswer},
	{method: "textDocument/selectionRange", places: selectionPlaces, answer: selectionAnswer},
	{method: "textDocument/signatureHelp", places: callPlaces, answer: signatureHelpAnswer},
	{method: "textDocument/foldingRange", places: wholeFiles, answer: listAnswer},
	{method: "textDocument/documentLink", places: wholeFiles, answer: listAnswer},
	{method: "textDocument/inlayHint", places: wholeRanges, answer: hintAnswer},
	{method: "textDocument/semanticTokens/full", places: wholeFiles, answer: tokenAnswer},
}

// intended lists the differences from gopls that are on purpose.
var intended = []struct {
	reason string
	match  func(d disagreement) bool
}{
	{
		"an import path leads to the package names, gopls to each file's text from the package clause on",
		func(d disagreement) bool {
			return d.method == "textDocument/definition" && strings.HasPrefix(d.identifier, `"`) &&
				slices.EqualFunc(d.ours, d.theirs, func(a, b string) bool { return startLine(a) == startLine(b) })
		},
	},
	{
		"document links: only addresses with http or https; gopls also takes a bare domain, or what looks like one",
		func(d disagreement) bool { return d.method == "textDocument/documentLink" && subset(d.ours, d.theirs) },
	},
	{
		"highlights: the x of a type switch is one variable, gopls takes each clause's for its own",
		func(d disagreement) bool {
			return d.method == "textDocument/documentHighlight" && strings.HasPrefix(d.identifier, switched)
		},
	},
	{
		"highlights: gopls takes every _ assigned to for one name",
		func(d disagreement) bool {
			return d.method == "textDocument/documentHighlight" && d.identifier == "_" && subset(d.ours, d.theirs)
		},
	},
	{
		"uses in the standard library and dependencies are not listed",
		func(d disagreement) bool {
			return d.method == "textDocument/references" && subset(d.ours, d.theirs) && subset(inModule(d.theirs), d.ours)
		},
	},
	{
		"calls through an interface without a name count, as for any interface the method satisfies",
		func(d disagreement) bool {
			// pointer.Elem satisfies interface{ Elem() types.Type }, and TypeName's
			// holder interface{ Obj() *types.TypeName }, which these call.
			extra := slices.DeleteFunc(slices.Clone(d.ours), func(l string) bool {
				return throughUnnamed(l) && !slices.Contains(d.theirs, l)
			})

			return d.method == "textDocument/references" && (d.identifier == "Elem" || d.identifier == "Obj") &&
				subset(extra, d.theirs) && subset(inModule(d.theirs), d.ours)
		},
	},
	{
		"gopls lists none of the uses of a generic method of the standard library",
		func(d disagreement) bool {
			return d.method == "textDocument/references" && (d.identifier == "Load" || d.identifier == "Store") &&
				len(inModule(d.theirs)) == 0 && subset(d.theirs, d.ours)
		},
	},
	{
		"implementations: types outside the module are not listed, nor interfaces of packages it neither imports nor mentions",
		func(d disagreement) bool {
			return d.method == "textDocument/implementation" && subset(d.ours, d.theirs) && subset(inModule(d.theirs), d.ours)
		},
	},
	{
		"implementations: gopls answers a use of a function value with the functions of its signature",
		func(d disagreement) bool {
			found := inModule(d.theirs)

			return d.method == "textDocument/implementation" && len(d.ours) == 0 && len(found) > 0 &&
				!slices.ContainsFunc(found, func(l string) bool { return textAt(l) != "func" })
		},
	},
	{
		"implementations: for a method of an error gopls names the type error, we Error or nothing",
		func(d disagreement) bool {
			ours := slices.DeleteFunc(slices.Clone(d.ours), isBuiltinFile)

			return d.method == "textDocument/implementation" && slices.ContainsFunc(d.theirs, isBuiltinFile) &&
				subset(ours, d.theirs) && subset(inModule(d.theirs), ours)
		},
	},
	{
		"incoming calls: gopls names the package of what is called, we that of the caller",
		sameCalls(func(string) bool { return false }),
	},
	{
		"incoming calls: callers in the standard library and dependencies are not listed",
		sameCalls(filepath.IsAbs),
	},
	{
		"incoming calls: gopls also lists uses that are no calls, such as function values",
		sameCalls(noCallInModule),
	},
	{
		"incoming calls: calls through an interface without a name count, as for references",
		func(d disagreement) bool {
			// The callers the entry for references is about.
			d.ours = slices.DeleteFunc(slices.Clone(d.ours), func(l string) bool {
				return throughUnnamed(l) && !slices.ContainsFunc(d.theirs, func(t string) bool { return anyCaller(t) == anyCaller(l) })
			})

			return (d.identifier == "Elem" || d.identifier == "Obj") && sameCalls(noCallInModule)(d)
		},
	},
	{
		"gopls notes the size, size class and offset of types and fields",
		rewritten(layout, ""),
	},
	{
		"gopls notes the embedded type a promoted member is reached through",
		rewritten(through, ""),
	},
	{
		"gopls repeats the comment builtin.go has after iota and nil",
		func(d disagreement) bool {
			return (d.identifier == "iota" || d.identifier == "nil") && rewritten(trailing, "")(d)
		},
	},
	{
		"gopls shows the whole const group of true and false",
		func(d disagreement) bool {
			return d.method == "textDocument/hover" && (d.identifier == "true" || d.identifier == "false") &&
				len(d.theirs) > 0 && d.theirs[0] == "const ("
		},
	},
	{
		"gopls writes int for the IntegerType that builtin.go declares",
		func(d disagreement) bool {
			return d.identifier == "make" && rewritten(variadicInt, "...IntegerType")(d)
		},
	},
	{
		"signature help: gopls writes int for the IntegerType that builtin.go declares",
		func(d disagreement) bool {
			return d.method == "textDocument/signatureHelp" &&
				slices.EqualFunc(d.ours, d.theirs, func(a, b string) bool { return strings.Replace(a, "...IntegerType", "...int", 1) == b })
		},
	},
	{
		"signature help: gopls shows nothing in the len of a constant",
		func(d disagreement) bool {
			return d.method == "textDocument/signatureHelp" && len(d.theirs) == 0 &&
				len(d.ours) == 1 && strings.HasPrefix(d.ours[0], "len(")
		},
	},
	{
		"signature help: at the start of a literal argument gopls shows nothing, we the call",
		func(d disagreement) bool {
			return d.method == "textDocument/signatureHelp" && d.identifier == startsLiteral && len(d.theirs) == 0
		},
	},
	{
		"signature help: gopls calls a function instantiated by name func, we by its name",
		func(d disagreement) bool {
			return d.method == "textDocument/signatureHelp" && len(d.ours) == 1 && len(d.theirs) == 1 &&
				strings.HasPrefix(d.theirs[0], "func(") && strings.HasSuffix(d.ours[0], strings.TrimPrefix(d.theirs[0], "func"))
		},
	},
	{
		"a constant: we show what is written and its value, gopls the value alone",
		func(d disagreement) bool {
			if d.method != "textDocument/hover" || len(d.ours) != 1 || len(d.theirs) != 1 {
				return false
			}

			declared, value, ok := strings.Cut(d.theirs[0], " = ")

			return ok && strings.HasPrefix(declared, "const ") &&
				strings.HasPrefix(d.ours[0], declared+" = ") && strings.HasSuffix(d.ours[0], " // "+value)
		},
	},
	{
		"gopls writes the method of error as no Go declaration does",
		rewritten(errorMethod, "(error) Error"),
	},
	{
		"gopls adds the declaration of what an alias stands for",
		func(d disagreement) bool {
			return d.method == "textDocument/hover" && len(d.ours) == 1 && strings.Contains(d.ours[0], " = ") &&
				len(d.theirs) > 1 && d.theirs[0] == d.ours[0]
		},
	},
	{
		"gopls drops the comments in a type of another module that belong to no field",
		func(d disagreement) bool {
			return d.method == "textDocument/hover" && subset(d.theirs, d.ours) &&
				!slices.ContainsFunc(d.ours, func(l string) bool {
					return !slices.Contains(d.theirs, l) && l != "" && !strings.HasPrefix(strings.TrimSpace(l), "//") &&
						!strings.HasPrefix(strings.TrimSpace(l), "/*")
				})
		},
	},
}

var (
	layout      = regexp.MustCompile(` // size=[^\n]*`)
	through     = regexp.MustCompile(` // through \*?[\w.]+(, \*?[\w.]+)*`)
	trailing    = regexp.MustCompile(`\t// [^\n]*`)
	variadicInt = regexp.MustCompile(`\.\.\.int\b`)
	errorMethod = regexp.MustCompile(`\(error\)\.Error`)
)

// rewritten matches hovers that agree once what old matches in gopls's is
// replaced by with.
func rewritten(old *regexp.Regexp, with string) func(disagreement) bool {
	return func(d disagreement) bool {
		theirs := old.ReplaceAllString(strings.Join(d.theirs, "\n"), with)
		return d.method == "textDocument/hover" && strings.Join(d.ours, "\n") == theirs
	}
}

var detailPackage = regexp.MustCompile(`"[^"]* • `)

// throughUnnamed reports whether line is in a file that calls through an
// interface without a name.
func throughUnnamed(line string) bool {
	return slices.ContainsFunc([]string{
		"pkg/analysis/field_reads.go:",
		"pkg/analysis/fieldlinks.go:",
		"pkg/refactor/change_signature_constant.go:",
		"pkg/refactor/generate.go:",
		"pkg/refactor/rename_clash.go:",
		"pkg/refactor/rename_instances.go:",
	}, func(file string) bool { return strings.HasPrefix(line, file) })
}

// sameCalls matches incoming calls that agree but for the package in an item's
// detail and what ignore drops of gopls's.
func sameCalls(ignore func(line string) bool) func(disagreement) bool {
	return func(d disagreement) bool {
		normalize := func(lines []string) []string {
			out := make([]string, len(lines))
			for i, l := range lines {
				out[i] = anyCaller(l)
			}

			slices.Sort(out)

			return out
		}

		theirs := slices.DeleteFunc(slices.Clone(d.theirs), ignore)

		return d.method == "callHierarchy/incomingCalls" && slices.Equal(normalize(d.ours), normalize(theirs))
	}
}

// anyCaller drops the package from an item's detail.
func anyCaller(line string) string { return detailPackage.ReplaceAllString(line, `"`) }

func noCallInModule(line string) bool { return filepath.IsAbs(line) || !isCall(line) }

// isCall reports whether what a line of callAnswer places is called there.
func isCall(line string) bool {
	path, _, _ := strings.Cut(line, ":")
	at := line[strings.LastIndexByte(line, ' ')+1:]
	_, after := sourceLine(path + ":" + at)
	// A type argument list may come between a function and its arguments.
	return strings.HasPrefix(after, "(") || strings.HasPrefix(after, "[")
}

// textAt is the source a location of locationAnswer covers.
func textAt(location string) string {
	text, _ := sourceLine(location)
	return text
}

// sourceLine returns what a location "path:line:column-line:column" covers of
// its first line, and what follows it there. Paths are from the module root.
func sourceLine(location string) (text, after string) {
	m := rangeOf.FindStringSubmatch(location)
	if m == nil {
		return "", ""
	}

	path := m[1]
	if !filepath.IsAbs(path) {
		path = filepath.Join("../..", path)
	}

	content, err := os.ReadFile(path)
	if err != nil {
		return "", ""
	}

	number := func(s string) int {
		n, _ := strconv.Atoi(s)
		return n - 1
	}

	from, errFrom := utf16Encoding.offset(content, position{number(m[2]), number(m[3])})
	to, errTo := utf16Encoding.offset(content, position{number(m[4]), number(m[5])})

	if errFrom != nil || errTo != nil || from > to {
		return "", ""
	}

	after, _, _ = strings.Cut(string(content[to:]), "\n")

	return string(content[from:to]), after
}

var rangeOf = regexp.MustCompile(`^(.*):(\d+):(\d+)-(\d+):(\d+)$`)

func isBuiltinFile(l string) bool { return strings.Contains(l, "/builtin/builtin.go:") }

// startLine cuts a location down to its file and first line.
func startLine(l string) string {
	parts := strings.Split(l, ":")
	return strings.Join(parts[:2], ":")
}

// inModule returns the locations below the module root, which are relative.
func inModule(locations []string) []string {
	return slices.DeleteFunc(slices.Clone(locations), filepath.IsAbs)
}

func subset(a, b []string) bool {
	return !slices.ContainsFunc(a, func(l string) bool { return !slices.Contains(b, l) })
}

// compared are the folders whose files are asked about, from the module root.
var compared = []string{"pkg/types", "internal/lsp", "pkg/navigation"}

// inFlight is how many requests a server has at once.
const inFlight = 32

type disagreement struct {
	method       string
	place        string // file:line:column, counted from 1
	identifier   string
	clause       bool // the identifier is the name in a package clause
	ours, theirs []string
}

func TestCompareWithGopls(t *testing.T) {
	gopls := os.Getenv("GOPLS_PATH")
	if gopls == "" {
		t.Skip("GOPLS_PATH is not set")
	}

	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}

	files, places := identifiers(t, root)

	ours, theirs := startOurs(t), startGopls(t, gopls, root)
	for _, p := range []*peer{ours, theirs} {
		p.initialize(t, root)
		p.open(files)
	}

	for _, c := range comparisons {
		places := places
		if c.places != nil {
			places = c.places(root, files)
		}

		t.Run(c.method, func(t *testing.T) {
			t.Parallel()

			ourPlaces, theirPlaces := places, places
			if c.of != "" {
				places, ourPlaces, theirPlaces = itemsOf(ours, theirs, c.of, places)
			}

			var a, b []reply

			var wg sync.WaitGroup

			wg.Go(func() { a = ours.askAll(c.method, ourPlaces) })
			wg.Go(func() { b = theirs.askAll(c.method, theirPlaces) })
			wg.Wait()

			if ours.isGone() || theirs.isGone() {
				t.Fatal("a server is gone")
			}

			counts := make(map[string]int)
			failed := 0

			for i, p := range places {
				d := disagreement{method: c.method, place: p.name, identifier: p.identifier, clause: p.clause, ours: answerOf(t, c, root, a[i]), theirs: answerOf(t, c, root, b[i])}
				if slices.Equal(d.ours, d.theirs) {
					continue
				}

				reason := intendedReason(d)
				if reason != "" {
					counts[reason]++
					continue
				}

				failed++
				if failed <= 40 || os.Getenv("COMPARE_ALL") != "" {
					t.Errorf("%s %s\n  ours:  %v\n  gopls: %v", d.place, d.identifier, d.ours, d.theirs)
				}
			}

			t.Logf("%d places, %d unexplained differences", len(places), failed)

			for reason, n := range counts {
				t.Logf("%d intended: %s", n, reason)
			}

			if failed > 0 {
				t.Fail()
			}
		})
	}
}

func intendedReason(d disagreement) string {
	for _, i := range intended {
		if i.match(d) {
			return i.reason
		}
	}

	return ""
}

// answerOf is nil for an error as for an empty result: both find nothing.
func answerOf(t *testing.T, c comparison, root string, r reply) []string {
	t.Helper()

	if r.Error != nil || string(r.Result) == "null" {
		return nil
	}

	return c.answer(t, root, r.Result)
}

func locationAnswer(t *testing.T, root string, result json.RawMessage) []string {
	t.Helper()

	var found []location

	err := json.Unmarshal(result, &found)
	if err != nil {
		t.Fatalf("%v: %s", err, result)
	}

	var out []string

	for _, l := range found {
		path, err := pathOf(l.URI)
		if err != nil {
			t.Fatal(err)
		}

		rel, err := filepath.Rel(root, path)
		if err == nil && filepath.IsLocal(rel) {
			path = rel
		}

		out = append(out, fmt.Sprintf("%s:%d:%d-%d:%d", path, l.Range.Start.Line+1, l.Range.Start.Character+1, l.Range.End.Line+1, l.Range.End.Character+1))
	}

	slices.Sort(out)

	return out
}

// itemsOf asks each server what method prepares at places, and returns those
// where both have an item, with what each is to be asked about.
func itemsOf(ours, theirs *peer, method string, places []comparedPlace) (kept, ourItems, theirItems []comparedPlace) {
	var a, b []reply

	var wg sync.WaitGroup

	wg.Go(func() { a = ours.askAll(method, places) })
	wg.Go(func() { b = theirs.askAll(method, places) })
	wg.Wait()

	about := func(p comparedPlace, r reply) (comparedPlace, bool) {
		var items []json.RawMessage

		if r.Error != nil || json.Unmarshal(r.Result, &items) != nil || len(items) == 0 {
			return p, false
		}

		p.params = map[string]any{"item": items[0]}

		return p, true
	}

	for i, p := range places {
		our, ok := about(p, a[i])
		their, both := about(p, b[i])

		if ok && both {
			kept, ourItems, theirItems = append(kept, p), append(ourItems, our), append(theirItems, their)
		}
	}

	return kept, ourItems, theirItems
}

// callAnswer is a line for each item, and for each range of a call: what is at
// its other end, and where the call is written.
func callAnswer(t *testing.T, root string, result json.RawMessage) []string {
	t.Helper()

	var found []struct {
		hierarchyItem
		From       *hierarchyItem `json:"from"`
		To         *hierarchyItem `json:"to"`
		FromRanges []span         `json:"fromRanges"`
	}

	err := json.Unmarshal(result, &found)
	if err != nil {
		t.Fatalf("%v: %s", err, result)
	}

	var out []string

	for _, f := range found {
		item := f.hierarchyItem

		switch {
		case f.From != nil:
			item = *f.From
		case f.To != nil:
			item = *f.To
		}

		path, err := pathOf(item.URI)
		if err != nil {
			t.Fatal(err)
		}

		rel, err := filepath.Rel(root, path)
		if err == nil && filepath.IsLocal(rel) {
			path = rel
		}

		at := item.SelectionRange.Start
		line := fmt.Sprintf("%s:%d:%d %s %d %q", path, at.Line+1, at.Character+1, item.Name, item.Kind, item.Detail)

		if len(f.FromRanges) == 0 {
			out = append(out, line)
		}

		for _, r := range f.FromRanges {
			out = append(out, fmt.Sprintf("%s %d:%d-%d:%d", line, r.Start.Line+1, r.Start.Character+1, r.End.Line+1, r.End.Character+1))
		}
	}

	slices.Sort(out)

	return out
}

// symbolAnswer is a line for each symbol, its children indented below it.
func symbolAnswer(t *testing.T, _ string, result json.RawMessage) []string {
	t.Helper()

	var found []documentSymbol

	err := json.Unmarshal(result, &found)
	if err != nil {
		t.Fatalf("%v: %s", err, result)
	}

	var out []string

	var add func(indent string, symbols []documentSymbol)

	add = func(indent string, symbols []documentSymbol) {
		for _, s := range symbols {
			out = append(out, fmt.Sprintf("%s%s %d %q %v %v", indent, s.Name, s.Kind, s.Detail, s.Range, s.SelectionRange))
			add(indent+"  ", s.Children)
		}
	}
	add("", found)

	return out
}

// wholeFiles is a place for each file, in the order of their names.
func wholeFiles(root string, files map[string]string) []comparedPlace {
	var out []comparedPlace

	for _, path := range slices.Sorted(maps.Keys(files)) {
		name := strings.TrimPrefix(path, root+string(filepath.Separator))
		params := map[string]any{"textDocument": map[string]any{"uri": uriOf(path)}}
		out = append(out, comparedPlace{name: name, identifier: filepath.Base(path), params: params})
	}

	return out
}

// signatureAnswer is the code a hover starts with, without the doc and links.
func signatureAnswer(t *testing.T, _ string, result json.RawMessage) []string {
	t.Helper()

	var h hover

	err := json.Unmarshal(result, &h)
	if err != nil {
		t.Fatalf("%v: %s", err, result)
	}

	_, code, _ := strings.Cut(h.Contents.Value, "```go\n")
	code, _, _ = strings.Cut(code, "\n```")

	return strings.Split(code, "\n")
}

type comparedPlace struct {
	name       string
	identifier string
	clause     bool
	params     map[string]any
}

// identifiers returns the compared files, and the start of every identifier and import path in them.
func identifiers(t *testing.T, root string) (files map[string]string, out []comparedPlace) {
	t.Helper()

	files = make(map[string]string)

	for _, dir := range compared {
		paths, err := filepath.Glob(filepath.Join(root, dir, "*.go"))
		if err != nil || len(paths) == 0 {
			t.Fatalf("no files in %s: %v", dir, err)
		}

		for _, path := range paths {
			content, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}

			files[path] = string(content)
			fset := token.NewFileSet()

			file, err := parser.ParseFile(fset, path, content, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}

			add := func(pos token.Pos, text string) {
				offset := fset.File(pos).Offset(pos)
				p := utf16Encoding.position(content, offset)
				name := fmt.Sprintf("%s/%s:%d:%d", dir, filepath.Base(path), p.Line+1, p.Character+1)
				out = append(out, comparedPlace{name: name, identifier: text, clause: pos == file.Name.Pos(), params: at(path, p.Line, p.Character)})
			}

			ast.Inspect(file, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.Ident:
					add(n.Pos(), n.Name)
				case *ast.ImportSpec:
					add(n.Path.Pos(), n.Path.Value)
				}

				return true
			})
		}
	}

	return files, out
}

// peer is a server that takes many requests at once.
type peer struct {
	in io.WriteCloser

	writing sync.Mutex

	mu      sync.Mutex
	waiting map[int]chan reply
	lastID  int
	gone    bool
}

func newPeer(in io.WriteCloser, out io.Reader) *peer {
	p := &peer{in: in, waiting: make(map[int]chan reply)}

	go p.read(bufio.NewReader(out))

	return p
}

func startOurs(t *testing.T) *peer {
	t.Helper()

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()

	go func() {
		err := Serve(inR, outW, slog.New(slog.NewTextHandler(io.Discard, nil)))
		outW.CloseWithError(err)
	}()

	t.Cleanup(func() { _ = inW.Close() })

	return newPeer(inW, outR)
}

func startGopls(t *testing.T, path, root string) *peer {
	t.Helper()

	cmd := exec.Command(path)
	cmd.Dir = root
	cmd.Stderr = os.Stderr

	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}

	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}

	err = cmd.Start()
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})

	return newPeer(in, out)
}

// read hands out replies and answers what the server asks with nothing, until
// out ends, which fails every request still waiting.
func (p *peer) read(out *bufio.Reader) {
	for {
		body, err := readBody(out)
		if err != nil {
			break
		}

		var m struct {
			reply
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Items []any `json:"items"`
			} `json:"params"`
		}

		err = json.Unmarshal(body, &m)
		if err != nil {
			break
		}

		if m.ID == nil {
			continue
		}

		if m.Method != "" {
			// workspace/configuration wants one result per item.
			var result any
			if m.Method == "workspace/configuration" {
				result = make([]any, len(m.Params.Items))
			}

			go p.write(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": result})

			continue
		}

		id, err := strconv.Atoi(string(m.ID))
		if err != nil {
			break
		}

		p.mu.Lock()
		p.waiting[id] <- m.reply

		delete(p.waiting, id)
		p.mu.Unlock()
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	p.gone = true

	for _, c := range p.waiting {
		close(c)
	}
}

func readBody(out *bufio.Reader) ([]byte, error) {
	header, err := textproto.NewReader(out).ReadMIMEHeader()
	if err != nil {
		return nil, err
	}

	length, err := strconv.Atoi(header.Get("Content-Length"))
	if err != nil {
		return nil, err
	}

	body := make([]byte, length)
	_, err = io.ReadFull(out, body)

	return body, err
}

// write drops errors: a server that is gone also ends read.
func (p *peer) write(m map[string]any) {
	p.writing.Lock()
	defer p.writing.Unlock()

	_ = writeMessage(p.in, m)
}

// send returns the channel the reply comes on, closed if the server goes first.
func (p *peer) send(method string, params any) <-chan reply {
	c := make(chan reply, 1)

	p.mu.Lock()
	if p.gone {
		p.mu.Unlock()
		close(c)

		return c
	}

	p.lastID++
	id := p.lastID
	p.waiting[id] = c
	p.mu.Unlock()

	p.write(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})

	return c
}

func (p *peer) initialize(t *testing.T, root string) {
	t.Helper()

	r, ok := <-p.send("initialize", map[string]any{
		"rootUri":               uriOf(root),
		"workspaceFolders":      []map[string]any{{"uri": uriOf(root), "name": "root"}},
		"initializationOptions": allHints,
		"capabilities": map[string]any{"textDocument": map[string]any{
			"hover":          map[string]any{"contentFormat": []string{"markdown"}},
			"documentSymbol": map[string]any{"hierarchicalDocumentSymbolSupport": true},
			"semanticTokens": map[string]any{
				"tokenTypes": navigation.TokenKinds, "tokenModifiers": navigation.TokenModifiers,
				"formats": []string{"relative"}, "requests": map[string]any{"full": true},
			},
		}},
	})
	if !ok || r.Error != nil {
		t.Fatalf("initialize: %+v", r.Error)
	}

	p.write(map[string]any{"jsonrpc": "2.0", "method": "initialized", "params": map[string]any{}})
}

// open sends the files as an editor would. gopls checks again for every
// request the packages with no open file.
func (p *peer) open(files map[string]string) {
	for path, text := range files {
		p.write(map[string]any{"jsonrpc": "2.0", "method": "textDocument/didOpen", "params": map[string]any{
			"textDocument": map[string]any{"uri": uriOf(path), "languageId": "go", "version": 1, "text": text},
		}})
	}
}

func (p *peer) isGone() bool {
	p.mu.Lock()
	defer p.mu.Unlock()

	return p.gone
}

// askAll returns the replies to method at places, in their order.
func (p *peer) askAll(method string, places []comparedPlace) []reply {
	out := make([]reply, len(places))
	free := make(chan struct{}, inFlight)

	var wg sync.WaitGroup

	for i, place := range places {
		free <- struct{}{}

		c := p.send(method, place.params)

		wg.Go(func() {
			out[i] = <-c

			<-free
		})
	}

	wg.Wait()

	return out
}
