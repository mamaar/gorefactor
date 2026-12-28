package lsp

import (
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/tools/go/packages"
)

// TestRandomRefactorings asks for actions at random places of the code below
// REFACTOR_ROOT, and compiles and tests what each accepted one leaves.
// REFACTOR_KINDS, if set, holds what the kinds to ask for contain.
func TestRandomRefactorings(t *testing.T) {
	source := os.Getenv("REFACTOR_ROOT")
	if source == "" {
		t.Skip("set REFACTOR_ROOT to the module to refactor")
	}

	seed, _ := strconv.ParseUint(os.Getenv("REFACTOR_SEED"), 10, 64)
	perKind, _ := strconv.Atoi(os.Getenv("REFACTOR_N"))
	random := rand.New(rand.NewPCG(seed, 1))
	root, mirror := copySources(t, source), copySources(t, source)

	sites := randomSites(t, root)
	c := generateClient(t, root)

	for _, a := range refactorings {
		of := sites[a.kind]
		random.Shuffle(len(of), func(i, j int) { of[i], of[j] = of[j], of[i] })

		only := os.Getenv("REFACTOR_KINDS")
		if only != "" && !slices.ContainsFunc(strings.Split(only, ","), func(k string) bool { return strings.Contains(a.kind, k) }) {
			continue
		}

		var offered, accepted, refusedCount, broken int

		reasons := map[string]int{}
		began := time.Now()

		for _, site := range of {
			if offered == perKind {
				break
			}

			actions := refactorActionsAt(t, c, site.path, site.within, a.kind)
			i := slices.IndexFunc(actions, func(x codeAction) bool { return x.Kind == a.kind })

			if i < 0 {
				continue
			}

			offered++

			r := c.resolve(t, actions[i])

			if r.Error != nil {
				refusedCount++
				reasons[shortReason(r.Error.Message)]++

				continue
			}

			accepted++

			var resolved codeAction

			err := json.Unmarshal(r.Result, &resolved)
			if err != nil {
				t.Fatal(err)
			}

			why := checkApplied(t, root, mirror, resolved, a.kind)
			if why != "" {
				broken++

				t.Errorf("BROKEN %s at %s %+v:\n%s", a.kind, strings.TrimPrefix(site.path, root), site.within, why)
			}
		}

		t.Logf("%s: %d candidates, %d offered, %d accepted, %d refused, %d broken, %s",
			a.kind, len(of), offered, accepted, refusedCount, broken, time.Since(began).Round(time.Second))

		for reason, n := range reasons {
			if n > 0 {
				t.Logf("    %d x %s", n, reason)
			}
		}
	}
}

// resolve is ask of codeAction/resolve, which warnings and progress come before.
func (c *client) resolve(tb testing.TB, action codeAction) reply {
	tb.Helper()

	c.lastID++
	c.send(tb, map[string]any{"id": c.lastID, "method": "codeAction/resolve", "params": action})

	r := c.receive(tb)
	for r.Method != "" {
		r = c.receive(tb)
	}

	if r.ID != c.lastID {
		tb.Fatalf("reply to %d, want %d", r.ID, c.lastID)
	}

	return r
}

// shortReason drops the names and places of a refusal, so that alike ones add up.
func shortReason(message string) string {
	words := strings.Fields(message)
	words = slices.DeleteFunc(words, func(w string) bool { return strings.ContainsAny(w, "/.`") || strings.Contains(w, ":") && len(w) > 12 })

	return strings.Join(words[:min(len(words), 12)], " ")
}

func copySources(t *testing.T, source string) string {
	t.Helper()

	root := t.TempDir()

	err := filepath.WalkDir(source, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		rel, _ := filepath.Rel(source, path)

		if d.IsDir() {
			if rel != "." && (strings.HasPrefix(d.Name(), ".") || d.Name() == "bin") {
				return filepath.SkipDir
			}

			return os.MkdirAll(filepath.Join(root, rel), 0o755)
		}

		if !d.Type().IsRegular() {
			return nil
		}

		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}

		return os.WriteFile(filepath.Join(root, rel), content, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}

	return root
}

// checkApplied compiles the packages that resolved changes, in mirror, and
// those that import them for a signature, and runs their quicker tests. It
// returns what failed, and leaves mirror as it was.
func checkApplied(t *testing.T, root, mirror string, resolved codeAction, kind string) string {
	t.Helper()

	restore := map[string][]byte{}

	var dirs, created []string

	defer func() {
		for _, path := range created {
			err := os.Remove(path)
			if err != nil {
				t.Error(err)
			}
		}
	}()

	for _, d := range resolved.Edit.DocumentChanges {
		if d.Kind != "" {
			continue
		}

		path, err := pathOf(d.TextDocument.URI)
		if err != nil {
			t.Fatal(err)
		}

		rel, err := filepath.Rel(root, path)
		if err != nil {
			t.Fatal(err)
		}

		to := filepath.Join(mirror, rel)

		content, err := os.ReadFile(to)

		switch {
		case errors.Is(err, fs.ErrNotExist):
			created = append(created, to)
		case err != nil:
			t.Fatal(err)
		default:
			restore[to] = content
		}

		after := edited(t, utf16Encoding, string(content), d.Edits)

		err = os.WriteFile(to, []byte(after), 0o644)
		if err != nil {
			t.Fatal(err)
		}

		for _, comment := range comments(t, restore[to]) {
			// A removed parameter takes the comments about it along.
			if !strings.Contains(after, comment) && !strings.HasPrefix(kind, refactorInline) {
				return "lost the comment " + comment + "\n" + after
			}
		}

		if dir := "./" + filepath.ToSlash(filepath.Dir(rel)); !slices.Contains(dirs, dir) {
			dirs = append(dirs, dir)
		}
	}

	defer func() {
		for path, content := range restore {
			err := os.WriteFile(path, content, 0o644)
			if err != nil {
				t.Fatal(err)
			}
		}
	}()

	patterns := dirs
	if strings.HasPrefix(kind, refactorRewrite) {
		patterns = []string{"./..."}
	}

	loaded, err := packages.Load(&packages.Config{
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedImports, Dir: mirror, Tests: true,
	}, patterns...)
	if err != nil {
		return err.Error()
	}

	var failed []string

	for _, p := range loaded {
		for _, e := range p.Errors {
			failed = append(failed, e.Error())
		}
	}

	if len(failed) > 0 {
		return strings.Join(failed[:min(len(failed), 5)], "\n") + "\n" + diffOf(restore)
	}

	// What is generated may change what the code does, as it is meant to.
	if kind == sourceAddTest || strings.HasSuffix(kind, "Tags") || strings.Contains(kind, ".fill") {
		return ""
	}

	quick := slices.DeleteFunc(slices.Clone(dirs), func(dir string) bool {
		return dir == "./internal/lsp" || dir == "./internal/mcp" || dir == "./pkg/mutation" || strings.HasPrefix(dir, "./tests") ||
			dir == "./pkg/refactor" || strings.HasPrefix(dir, "./cmd")
	})
	if len(quick) == 0 {
		return ""
	}

	cmd := exec.CommandContext(t.Context(), "go", append([]string{"test", "-vet=off"}, quick...)...)
	cmd.Dir = mirror

	out, err := cmd.CombinedOutput()
	if err != nil {
		return "tests fail:\n" + string(out[max(0, len(out)-2000):]) + diffOf(restore)
	}

	return ""
}

func diffOf(restore map[string][]byte) string {
	var out strings.Builder

	for path, before := range restore {
		old := path + ".orig"

		if os.WriteFile(old, before, 0o644) != nil {
			continue
		}

		diff, _ := exec.Command("diff", "-u", old, path).Output()
		out.Write(diff[:min(len(diff), 3000)])

		_ = os.Remove(old)
	}

	return out.String()
}

func comments(t *testing.T, src []byte) []string {
	t.Helper()

	if src == nil {
		return nil // a new file
	}

	file, err := parser.ParseFile(token.NewFileSet(), "", src, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}

	var out []string

	for _, group := range file.Comments {
		for _, c := range group.List {
			out = append(out, c.Text)
		}
	}

	return out
}

type site struct {
	path   string
	within span
}

// randomSites returns, by kind of action, places where it might apply.
func randomSites(t *testing.T, root string) map[string][]site {
	t.Helper()

	sites := map[string][]site{}

	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if d.IsDir() && d.Name() == "testdata" {
			return filepath.SkipDir
		}

		if d.IsDir() || !strings.HasSuffix(path, ".go") {
			return nil
		}

		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}

		fset := token.NewFileSet()

		file, err := parser.ParseFile(fset, path, content, parser.ParseComments)
		if err != nil {
			return nil //nolint:nilerr // nothing is offered there
		}

		add := func(kind string, from, to token.Pos) {
			sites[kind] = append(sites[kind], site{path, span{
				utf16Encoding.position(content, fset.Position(from).Offset), utf16Encoding.position(content, fset.Position(to).Offset),
			}})
		}

		ast.Inspect(file, func(n ast.Node) bool {
			var list []ast.Stmt

			switch n := n.(type) {
			case *ast.BlockStmt:
				list = n.List
			case *ast.CaseClause:
				list = n.Body
			case *ast.TypeSpec:
				add("refactor.extract.interface", n.Name.Pos(), n.Name.Pos())

				if _, structure := n.Type.(*ast.StructType); structure {
					add("refactor.rewrite.addTags", n.Name.Pos(), n.Name.Pos())
					add("refactor.rewrite.removeTags", n.Name.Pos(), n.Name.Pos())
				}
			case *ast.CompositeLit:
				add("refactor.rewrite.fillStruct", n.Lbrace+1, n.Lbrace+1)
				add("refactor.rewrite.splitLines", n.Lbrace+1, n.Lbrace+1)
				add("refactor.rewrite.joinLines", n.Lbrace+1, n.Lbrace+1)
			case *ast.IfStmt:
				add("refactor.rewrite.invertIf", n.Pos(), n.Pos())
			case *ast.SwitchStmt:
				add("refactor.rewrite.fillSwitch", n.Body.Lbrace, n.Body.Lbrace)
			case *ast.TypeSwitchStmt:
				add("refactor.rewrite.fillSwitch", n.Body.Lbrace, n.Body.Lbrace)
			case *ast.BasicLit:
				add("refactor.extract.constant", n.Pos(), n.Pos())

				if n.Kind == token.STRING {
					add("refactor.rewrite.changeQuote", n.Pos(), n.End())
				}
			case *ast.BinaryExpr:
				add("refactor.extract.variable", n.Pos(), n.End())
			case *ast.CallExpr:
				add("refactor.extract.variable", n.Pos(), n.End())
				add("refactor.rewrite.splitLines", n.Lparen+1, n.Lparen+1)
				add("refactor.rewrite.joinLines", n.Lparen+1, n.Lparen+1)

				switch fun := n.Fun.(type) {
				case *ast.Ident:
					add("refactor.inline.call", fun.Pos(), fun.Pos())
				case *ast.SelectorExpr:
					add("refactor.inline.call", fun.Sel.Pos(), fun.Sel.Pos())
				}
			case *ast.Ident:
				if n.Obj != nil && n.Obj.Kind == ast.Var {
					add("refactor.inline.variable", n.Pos(), n.Pos())
				}
			case *ast.FuncDecl:
				add(sourceAddTest, n.Name.Pos(), n.Name.Pos())
				add("refactor.rewrite.splitLines", n.Type.Params.Opening+1, n.Type.Params.Opening+1)
				add("refactor.rewrite.joinLines", n.Type.Params.Opening+1, n.Type.Params.Opening+1)

				var names []*ast.Ident
				for _, f := range n.Type.Params.List {
					names = append(names, f.Names...)
				}

				for i, name := range names {
					for _, kind := range []string{"removeParam", "moveParamLeft", "moveParamRight"} {
						add("refactor.rewrite."+kind, name.Pos(), name.Pos())
					}

					if i > 0 {
						add("refactor.rewrite.groupParams", names[i-1].Pos(), name.End())
					}
				}
			}

			// Runs of one to four statements.
			for i := range list {
				for j := i; j < min(i+4, len(list)); j++ {
					add("refactor.extract.function", list[i].Pos(), list[j].End())
					add("refactor.extract.method", list[i].Pos(), list[j].End())
				}
			}

			return true
		})

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	return sites
}
