package mutation

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"math"
	"os/exec"
	"strconv"
	"strings"
)

// lines is a range of lines, the last one included.
type lines struct{ first, last int }

// changedLines returns the lines of the Go files under root that differ from
// the git revision since, by path relative to root. All of an untracked file counts.
func changedLines(root, since string) (map[string][]lines, error) {
	if strings.HasPrefix(since, "-") {
		return nil, fmt.Errorf("%q is not a git revision", since)
	}

	diff, err := git(root, "-c", "core.quotePath=false", "diff", "--unified=0", "--no-color", "--no-ext-diff", "--no-renames", "--relative",
		"--src-prefix=a/", "--dst-prefix=b/", since, "--", "*.go")
	if err != nil {
		return nil, err
	}

	changed := make(map[string][]lines)
	file := ""

	for scan := bufio.NewScanner(bytes.NewReader(diff)); scan.Scan(); {
		line := scan.Text()

		name, ok := strings.CutPrefix(line, "+++ b/")
		if ok {
			file = strings.TrimSuffix(name, "\t") // git ends a name with spaces in a tab
			continue
		}

		// @@ -10,2 +12,3 @@ func F() {
		hunk, ok := strings.CutPrefix(line, "@@ -")
		if !ok {
			continue
		}

		_, added, _ := strings.Cut(hunk, " +")
		added, _, _ = strings.Cut(added, " ")
		start, count, counted := strings.Cut(added, ",")

		first, err := strconv.Atoi(start)
		if err != nil {
			return nil, fmt.Errorf("git diff printed %q", line)
		}

		n := 1
		if counted {
			n, err = strconv.Atoi(count)
			if err != nil {
				return nil, fmt.Errorf("git diff printed %q", line)
			}
		}

		if n > 0 {
			changed[file] = append(changed[file], lines{first, first + n - 1})
		}
	}

	untracked, err := git(root, "ls-files", "-z", "--others", "--exclude-standard", "--", "*.go")
	if err != nil {
		return nil, err
	}

	for name := range strings.SplitSeq(string(untracked), "\x00") {
		if name != "" {
			changed[name] = []lines{{1, math.MaxInt}}
		}
	}

	return changed, nil
}

func git(dir string, args ...string) ([]byte, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir

	out, err := cmd.Output()

	exit, ok := errors.AsType[*exec.ExitError](err)
	if ok {
		return nil, fmt.Errorf("git: %s", bytes.TrimSpace(exit.Stderr))
	}

	if err != nil {
		return nil, fmt.Errorf("git: %w", err)
	}

	return out, nil
}
