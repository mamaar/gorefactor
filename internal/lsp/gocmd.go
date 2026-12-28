package lsp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/version"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/mod/modfile"

	"github.com/mamaar/gorefactor/pkg/analysis"
)

// goCopy is how to run go commands on a module without them writing its files:
// they read and write copies in dir.
type goCopy struct {
	dir  string   // holds the copies
	in   string   // the folder of the module, where the commands run
	args []string // flags that name the copies
	env  []string
}

// offline keeps a go command off the network. GOPROXY=off alone does not: modules
// that GOPRIVATE or GONOPROXY name are fetched past it.
func offline() []string {
	return []string{"GOPROXY=off", "GONOPROXY=none", modFlag("readonly")}
}

// modFlag sets -mod for a go command, after the flags of the environment.
func modFlag(mode string) string {
	return "GOFLAGS=" + os.Getenv("GOFLAGS") + " -mod=" + mode
}

// vendored reports whether go builds the module of the go.mod file at path,
// whose text is content, from its vendor folder.
func vendored(path string, content []byte) bool {
	file, err := modfile.ParseLax(path, content, nil)
	// Before go 1.14 it takes -mod=vendor to say so.
	if err != nil || file.Go == nil || version.Compare("go"+file.Go.Version, "go1.14") < 0 {
		return false
	}

	_, err = os.Stat(filepath.Join(filepath.Dir(path), "vendor", "modules.txt"))

	return err == nil
}

// run returns the output of the go command made of verb, the flags that name the
// copies and args. A failure is what the command said.
func (c *goCopy) run(ctx context.Context, verb []string, args ...string) ([]byte, error) {
	//nolint:gosec // the arguments are checked module and import paths
	cmd := exec.CommandContext(ctx, "go", append(append(append([]string{}, verb...), c.args...), args...)...)
	cmd.Dir = c.in
	cmd.Env = append(os.Environ(), c.env...)
	cmd.WaitDelay = time.Second // what go started may hold the pipes open

	var stdout, stderr bytes.Buffer

	cmd.Stdout, cmd.Stderr = &stdout, &stderr

	err := cmd.Run()

	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	_, exited := errors.AsType[*exec.ExitError](err)
	if exited {
		return nil, &goFailure{said: reason(stderr.String())}
	}

	if err != nil {
		return nil, fmt.Errorf("run go: %w", err)
	}

	return stdout.Bytes(), nil
}

// reason is what a failed go command said without the progress before it, as
// some editors show the first line only.
func reason(said string) string {
	lines := strings.Split(strings.TrimSpace(said), "\n")

	for len(lines) > 1 && progress.MatchString(lines[0]) {
		lines = lines[1:]
	}

	// The first line may end where the reason starts, on indented lines.
	return strings.ReplaceAll(strings.Join(lines, "\n"), "\n\t", " ")
}

var progress = regexp.MustCompile(`^go: (downloading|finding module for package|found|added|upgraded|removed) `)

// goFailure is a go command that ran and failed.
type goFailure struct{ said string }

func (f *goFailure) Error() string { return f.said }

func (c *goCopy) remove() { _ = os.RemoveAll(c.dir) }

// write puts content in the file name of the copies, and returns its path.
func (c *goCopy) write(name string, content []byte) (string, error) {
	path := filepath.Join(c.dir, name)

	err := os.WriteFile(path, content, 0o600)
	if err != nil {
		return "", fmt.Errorf("copy: %w", err)
	}

	return path, nil
}

// overlay has the commands read the text of replaced, by path, for those files.
func (c *goCopy) overlay(replaced analysis.Overlay) error {
	files := make(map[string]string, len(replaced))

	for path, content := range replaced {
		copied, err := c.write(strconv.Itoa(len(files))+filepath.Ext(path), content)
		if err != nil {
			return err
		}

		files[path] = copied
	}

	content, err := json.Marshal(map[string]any{"Replace": files})
	if err != nil {
		return fmt.Errorf("copy: %w", err)
	}

	path, err := c.write("overlay.json", content)
	c.args = append(c.args, "-overlay="+path)

	return err
}

func newCopy(in string, env []string) (*goCopy, error) {
	dir, err := os.MkdirTemp("", "gorefactor-mod-*")
	if err != nil {
		return nil, fmt.Errorf("copy: %w", err)
	}

	return &goCopy{dir: dir, in: in, env: env}, nil
}

// copyModule copies the module files of the module in the folder in, mod being
// the text of its go.mod and sum that of its go.sum, nil when it has none. The
// module is taken on its own, without a go.work.
func copyModule(in string, mod, sum []byte, unsaved analysis.Overlay, env []string) (*goCopy, error) {
	c, err := newCopy(in, append(env, "GOWORK=off"))
	if err != nil {
		return nil, err
	}

	path, err := c.write("go.mod", mod)
	c.args = []string{"-modfile=" + path}

	if err == nil && sum != nil {
		_, err = c.write("go.sum", sum)
	}

	if err == nil {
		err = c.overlay(unsaved)
	}

	if err != nil {
		c.remove()
		return nil, err
	}

	return c, nil
}

// copyWork copies the go.work file at work, whose text is content, for commands
// in the folder in. Its go.work.sum is what such commands may write.
func copyWork(in, work string, content []byte, unsaved analysis.Overlay, env []string) (*goCopy, error) {
	parsed, err := modfile.ParseWork(work, content, nil)
	if err != nil {
		return nil, fmt.Errorf("copy: %w", err)
	}

	// The copy is elsewhere, so the folders it names must be absolute.
	absolute := func(line *modfile.Line, path string) {
		if !filepath.IsAbs(path) {
			line.Token[len(line.Token)-1] = modfile.AutoQuote(filepath.Join(filepath.Dir(work), filepath.FromSlash(path)))
		}
	}

	for _, use := range parsed.Use {
		absolute(use.Syntax, use.Path)
	}

	for _, r := range parsed.Replace {
		if r.New.Version == "" {
			absolute(r.Syntax, r.New.Path)
		}
	}

	c, err := newCopy(in, env)
	if err != nil {
		return nil, err
	}

	path, err := c.write("go.work", modfile.Format(parsed.Syntax))
	c.env = append(c.env, "GOWORK="+path)

	sum, readErr := os.ReadFile(work + ".sum")
	switch {
	case err != nil:
	case readErr == nil:
		_, err = c.write("go.work.sum", sum)
	case !errors.Is(readErr, fs.ErrNotExist):
		err = fmt.Errorf("copy: %w", readErr)
	}

	if err == nil {
		err = c.overlay(unsaved)
	}

	if err != nil {
		c.remove()
		return nil, err
	}

	return c, nil
}
