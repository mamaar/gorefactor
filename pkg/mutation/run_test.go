package mutation

import (
	"bytes"
	"io"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mamaar/gorefactor/pkg/analysis"
)

func runModule(t *testing.T) (*analysis.View, string) {
	t.Helper()

	root := t.TempDir()

	err := os.CopyFS(root, os.DirFS(filepath.Join("testdata", "run")))
	if err != nil {
		t.Fatal(err)
	}

	return loadModule(t, root), root
}

func loadModule(t *testing.T, root string) *analysis.View {
	t.Helper()

	set, err := analysis.LoadWorkspaceSet(root, analysis.DefaultBuildConfig(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}

	return set.Primary()
}

func runScope(t *testing.T, scope Scope, opts Options) *Report {
	t.Helper()

	v, _ := runModule(t)

	plan, err := NewPlan(v, scope)
	if err != nil {
		t.Fatal(err)
	}

	run := Start(t.Context(), plan, opts)
	<-run.Done()

	report := run.Report()
	if report.Err != nil {
		t.Fatal(report.Err)
	}

	return report
}

func TestRun(t *testing.T) {
	t.Parallel()

	report := runScope(t, Scope{Package: "lib"}, Options{})

	for _, want := range []struct {
		fn       string
		operator Operator
		status   Status
		killedBy string
	}{
		{"Checked", FlipComparison, Killed, "lib:TestChecked"},
		{"Unchecked", FlipComparison, Survived, ""},
		{"Unreached", FlipComparison, Killed, "use:TestUse"},
		{"FromOutside", FlipComparison, Killed, "lib:lib_test.TestSame"},
		{"FromParallel", FlipComparison, Killed, "lib:TestParallel"},
		{"Countdown", SwapArithmetic, TimedOut, ""},
		{"Background", SwapArithmetic, Killed, "lib:TestBackground"},
		{"Grow", DeleteStatement, TimedOut, ""},
		{"Cached", SwapArithmetic, Killed, ""},
		{"Raise", NegateCondition, Killed, "lib:TestRaise"},
		{"Raise", FlipComparison, Survived, ""},
		{"init", SwapArithmetic, Killed, "lib:TestSize"},
	} {
		i := slices.IndexFunc(report.Results, func(r Result) bool { return r.Func == want.fn && r.Operator == want.operator })
		if i < 0 {
			t.Errorf("%s of %s: no result", want.operator, want.fn)
			continue
		}

		r := report.Results[i]
		if r.Status != want.status || want.killedBy != "" && r.KilledBy != want.killedBy {
			t.Errorf("%s of %s: %s by %q, want %s by %q", want.operator, want.fn, r.Status, r.KilledBy, want.status, want.killedBy)
		}
	}

	for _, r := range report.Results {
		if slices.Contains(r.Tests, "lib:TestFailing") || slices.Contains(r.Tests, "lib:TestExiting") {
			t.Errorf("%s counts a test that fails by itself: %q", r.ID, r.Tests)
		}
	}

	slices.Sort(report.Unusable)

	if !slices.Equal(report.Unusable, []string{"lib:TestExiting", "lib:TestFailing"}) {
		t.Errorf("unusable tests = %q", report.Unusable)
	}
}

func statuses(report *Report) map[string]Status {
	out := make(map[string]Status)
	for _, r := range report.Results {
		out[r.ID] = r.Status
	}

	return out
}

func TestRun_OneProcessPerMutantAgrees(t *testing.T) {
	t.Parallel()

	shared, isolated := statuses(runScope(t, Scope{Package: "lib"}, Options{})), statuses(runScope(t, Scope{Package: "lib"}, Options{Isolate: true}))

	for id, status := range shared {
		if isolated[id] != status {
			t.Errorf("%s: %s, but %s on its own", id, status, isolated[id])
		}
	}
}

func TestRun_OwnTestsOnly(t *testing.T) {
	t.Parallel()

	report := runScope(t, Scope{Package: "lib", Function: "Unreached"}, Options{OwnTests: true})

	for _, r := range report.Results {
		if r.Func != "Unreached" || r.Status != Uncovered {
			t.Errorf("%s: %s, want only uncovered mutants of Unreached", r.ID, r.Status)
		}
	}

	if len(report.Results) == 0 {
		t.Error("no results")
	}
}

func TestPlan_ChangedLines(t *testing.T) {
	t.Parallel()

	_, root := runModule(t)

	git := func(args ...string) {
		t.Helper()

		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
		cmd.Dir = root

		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %q: %v\n%s", args, err, out)
		}
	}

	git("init", "-q")
	git("add", "lib")
	git("commit", "-q", "-m", "lib")

	lib := filepath.Join(root, "lib", "lib.go")

	src, err := os.ReadFile(lib)
	if err != nil {
		t.Fatal(err)
	}

	src = bytes.Replace(src, []byte("return a > b }"), []byte("return a >= b }"), 1)
	src = bytes.Replace(src, []byte("\tn -= 1\n"), nil, 1) // a hunk that only deletes

	err = os.WriteFile(lib, src, 0o600)
	if err != nil {
		t.Fatal(err)
	}

	v := loadModule(t, root)

	plan, err := NewPlan(v, Scope{ChangedSince: "HEAD"})
	if err != nil {
		t.Fatal(err)
	}

	funcs := make(map[string]bool)
	for _, m := range plan.Mutants {
		funcs[m.File+":"+m.Func] = true
	}

	got := slices.Sorted(maps.Keys(funcs))
	if want := []string{"lib/lib.go:Unchecked", "use/use.go:Use"}; !slices.Equal(got, want) {
		t.Errorf("mutants in %q, want the edited function and the untracked file %q", got, want)
	}

	for _, scope := range []Scope{{ChangedSince: "nothing"}, {ChangedSince: "--output=x"}, {File: "lib/none.go"}, {Package: "none"}} {
		_, err := NewPlan(v, scope)
		if err == nil {
			t.Errorf("%+v: no error", scope)
		}
	}
}

// A child process that a test leaves behind could spin for ever on a mutant.
func TestRun_EndsChildProcesses(t *testing.T) {
	_, err := exec.LookPath("sleep")
	if err != nil || runtime.GOOS == "windows" {
		t.Skip("needs sleep and process groups")
	}

	root := t.TempDir()
	pids := filepath.Join(t.TempDir(), "pids")

	t.Setenv("CHILD_PIDS", pids)

	for name, content := range map[string]string{
		"go.mod": "module example.com/child\n\ngo 1.22\n",
		"a.go":   "package child\n\nfunc Less(a, b int) bool { return a < b }\n",
		"a_test.go": `package child

import ("fmt"; "os"; "os/exec"; "testing")

func TestLess(t *testing.T) {
	Less(1, 2)
	cmd := exec.Command("sleep", "100")
	if err := cmd.Start(); err != nil { t.Fatal(err) }
	f, err := os.OpenFile(os.Getenv("CHILD_PIDS"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil { t.Fatal(err) }
	fmt.Fprintln(f, cmd.Process.Pid)
}
`,
	} {
		err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o600)
		if err != nil {
			t.Fatal(err)
		}
	}

	plan, err := NewPlan(loadModule(t, root), Scope{})
	if err != nil {
		t.Fatal(err)
	}

	<-Start(t.Context(), plan, Options{}).Done()

	content, err := os.ReadFile(pids)
	if err != nil {
		t.Fatal(err)
	}

	for pid := range strings.FieldsSeq(string(content)) {
		state, err := exec.Command("ps", "-o", "stat=", "-p", pid).Output()
		if err == nil && !strings.HasPrefix(string(state), "Z") {
			t.Errorf("process %s is still there: %s", pid, state)
		}
	}
}

func TestRun_TestsThatDoNotBuildAreSkipped(t *testing.T) {
	t.Parallel()

	_, root := runModule(t)

	err := os.WriteFile(filepath.Join(root, "use", "broken_test.go"), []byte("package use\n\nvar _ = missing\n"), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	plan, err := NewPlan(loadModule(t, root), Scope{Function: "Unreached"})
	if err != nil {
		t.Fatal(err)
	}

	run := Start(t.Context(), plan, Options{})
	<-run.Done()

	report := run.Report()
	if report.Err != nil || !strings.Contains(report.Skipped["use (tests)"], "undefined: missing") || report.Results[0].Status != Uncovered {
		t.Errorf("%v, skipped %q, %s", report.Err, report.Skipped, report.Results[0].Status)
	}
}

func TestPlan_PackageThatUsesTheNameOfTheSwitches(t *testing.T) {
	t.Parallel()

	_, root := runModule(t)

	err := os.WriteFile(filepath.Join(root, "use", "name.go"), []byte("package use\n\nfunc gorefactormut(a int) bool { return a > 1 }\n\nvar _ = gorefactormut\n"), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	plan, err := NewPlan(loadModule(t, root), Scope{Package: "use"})
	if err != nil {
		t.Fatal(err)
	}

	if len(plan.Mutants) == 0 || len(plan.Skipped) > 0 {
		t.Errorf("%d mutants, skipped %q", len(plan.Mutants), plan.Skipped)
	}
}

func TestRun_MutantWithTestsLeftOutIsUndecided(t *testing.T) {
	t.Parallel()

	scope := Scope{Function: "FromOutside"}

	for limit, want := range map[time.Duration]Status{time.Nanosecond: Undecided, 0: Killed} {
		report := runScope(t, scope, Options{TestTime: limit})

		i := slices.IndexFunc(report.Results, func(r Result) bool { return r.Operator == FlipComparison })
		if got := report.Results[i]; got.Status != want {
			t.Errorf("with %v for tests: %s by %q, want %s", limit, got.Status, got.KilledBy, want)
		}
	}
}
