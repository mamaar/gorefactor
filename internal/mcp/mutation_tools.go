package mcp

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mamaar/gorefactor/pkg/mutation"
	"github.com/mamaar/gorefactor/pkg/types"
)

const (
	mutationWait     = 30 * time.Second // below the time clients commonly wait for a tool
	maxMutationWait  = 10 * time.Minute
	maxMutantCode    = 400 // bytes of original and of mutated code in a report
	maxMutantTests   = 5
	maxReportMutants = 50
)

// mutationJob is a run with what is needed to find it again.
type mutationJob struct {
	id     string
	root   string
	run    *mutation.Run
	cancel context.CancelFunc
}

// mutationJobs holds the latest job. Only one runs at a time, as two would
// slow each other down and make tests time out.
type mutationJobs struct {
	starting sync.Mutex // held while one job gives way to the next

	mu     sync.Mutex
	count  int
	latest *mutationJob
}

// start replaces the latest job and returns the new one, with the ID of the
// one it stopped, if that was still running.
func (j *mutationJobs) start(root string, plan *mutation.Plan, opts mutation.Options) (*mutationJob, string) {
	j.starting.Lock()
	defer j.starting.Unlock()

	stopped := j.stop()

	j.mu.Lock()
	defer j.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	j.count++
	j.latest = &mutationJob{id: fmt.Sprintf("mut-%d", j.count), root: root, run: mutation.Start(ctx, plan, opts), cancel: cancel}

	return j.latest, stopped
}

// stop ends the latest job if it is still running, and returns its ID then.
func (j *mutationJobs) stop() string {
	job, err := j.get("")
	if err != nil || job.done() {
		return ""
	}

	job.cancel()
	<-job.run.Done()

	return job.id
}

// get returns the job with the given ID, or the latest for "".
func (j *mutationJobs) get(id string) (*mutationJob, error) {
	j.mu.Lock()
	defer j.mu.Unlock()

	if j.latest == nil {
		return nil, errors.New("no mutation job yet: start one with mutation_run")
	}

	if id != "" && id != j.latest.id {
		return nil, fmt.Errorf("no job %q: only the results of the latest, %s, are kept", id, j.latest.id)
	}

	return j.latest, nil
}

func (j *mutationJob) done() bool {
	select {
	case <-j.run.Done():
		return true
	default:
		return false
	}
}

type MutationRunInput struct {
	Job          string `json:"job,omitempty" jsonschema:"ID of a job to wait for instead of starting one; leave out the other fields except wait_seconds"`
	Package      string `json:"package,omitempty" jsonschema:"package to mutate (path or import path), or ./... for the whole workspace"`
	File         string `json:"file,omitempty" jsonschema:"file to mutate, relative to the workspace root"`
	Function     string `json:"function,omitempty" jsonschema:"function to mutate: Name, or Type.Method"`
	ChangedSince string `json:"changed_since,omitempty" jsonschema:"git revision: mutate only lines that differ from it, e.g. HEAD or main"`
	OwnTestsOnly bool   `json:"own_tests_only,omitempty" jsonschema:"do not try what a package's own tests miss with the tests of packages that import it (faster)"`
	Isolate      bool   `json:"isolate,omitempty" jsonschema:"one process per mutant, for tests that depend on global state (slower)"`
	Parallel     int    `json:"parallel,omitempty" jsonschema:"test processes at a time (default half the CPUs); 1 for tests that share files or ports"`
	TestSeconds  int    `json:"test_seconds,omitempty" jsonschema:"time the tests of one folder may take for one mutant (default 5); the slowest are left out, so raise it to settle undecided mutants"`
	WaitSeconds  int    `json:"wait_seconds,omitempty" jsonschema:"how long to wait for the job to finish before returning its progress (default 30)"`
}

type MutationReportInput struct {
	Job      string `json:"job,omitempty" jsonschema:"job ID (default: the latest)"`
	Status   string `json:"status,omitempty" jsonschema:"survived (default), undecided (slow tests left out), uncovered, killed, timeout, unsupported, ignored or pending"`
	Package  string `json:"package,omitempty" jsonschema:"only mutants of this package"`
	File     string `json:"file,omitempty" jsonschema:"only mutants of this file, relative to the workspace root"`
	Function string `json:"function,omitempty" jsonschema:"only mutants of this function: Name, or Type.Method"`
	Limit    int    `json:"limit,omitempty" jsonschema:"mutants to return (default 1, at most 50)"`
	Offset   int    `json:"offset,omitempty" jsonschema:"mutants to pass over"`
}

type MutationIgnoreInput struct {
	ID     string `json:"id" jsonschema:"mutant ID from mutation_report"`
	Reason string `json:"reason" jsonschema:"why no test can tell the mutant from the original code"`
}

// MutationSummary is the state of a job.
type MutationSummary struct {
	Job   string `json:"job"`
	State string `json:"state"` // running, done or failed
	Stage string `json:"stage,omitempty"`
	Error string `json:"error,omitempty"`
	// StoppedJob is the job that had to end for this one to start.
	StoppedJob    string             `json:"stopped_job,omitempty"`
	Mutants       int                `json:"mutants"`
	Packages      []MutationPackage  `json:"packages"`
	Skipped       map[string]string  `json:"skipped,omitempty"`
	UnusableTests []string           `json:"unusable_tests,omitempty"` // fail without any mutant
	Seconds       map[string]float64 `json:"seconds"`
	Next          string             `json:"next"`
}

// MutationPackage counts the mutants of a package by status.
type MutationPackage struct {
	Package string                  `json:"package"`
	Score   *float64                `json:"score,omitempty"` // percent noticed; absent while mutants are pending
	Counts  map[mutation.Status]int `json:"counts"`
}

// MutantInfo is a mutant in a report.
type MutantInfo struct {
	ID       string            `json:"id"`
	Status   mutation.Status   `json:"status"`
	File     string            `json:"file"`
	Line     int               `json:"line"`
	Column   int               `json:"column"`
	Function string            `json:"function"`
	Operator mutation.Operator `json:"operator"`
	Original string            `json:"original"`
	Mutated  string            `json:"mutated"`
	KilledBy string            `json:"killed_by,omitempty"`
	Tests    []string          `json:"tests,omitempty"`
	// MoreTests counts the covering tests that are not listed.
	MoreTests int `json:"more_tests,omitempty"`
	// TestsNotRun counts those left out for taking too long.
	TestsNotRun int `json:"tests_not_run,omitempty"`
	// LeavesUnused is set when the edit by itself does not compile.
	LeavesUnused bool `json:"leaves_unused,omitempty"`
}

func registerMutationTools(s *mcpsdk.Server, state *MCPServer) {
	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name: "mutation_run",
		Description: "Mutation testing: make small changes (mutants) to the code in scope and check that a test fails for each. Returns a score per package and a job ID; a mutant that survives shows something no test checks. " +
			"Needs at least one of package, file, function and changed_since. The job goes on in the background when it takes longer than wait_seconds: call again with `job` to wait for it, then use mutation_report. " +
			"Source files are not touched, but tests run in their real folders with this server's permissions and with broken code, so keep away from code that deletes files or reaches real services. Starting a job stops the one that is running.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in MutationRunInput) (*mcpsdk.CallToolResult, any, error) {
		wait := mutationWait
		if in.WaitSeconds > 0 {
			wait = min(time.Duration(in.WaitSeconds)*time.Second, maxMutationWait)
		}

		job, stopped, err := mutationJobFor(state, in)
		if err != nil {
			return errResult(err), nil, nil
		}

		awaitMutation(ctx, req, job, wait)

		out := summarizeMutation(job)
		out.StoppedJob = stopped

		return textResult(out), nil, nil
	})

	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name: "mutation_report",
		Description: "List mutants of a mutation_run job with file, line, original and mutated code and the tests that reach them. Returns one surviving mutant by default: add or strengthen a test that fails for it, or mark it with mutation_ignore if it behaves like the original, then go on with the next `offset`. " +
			"Look at status uncovered for code no test reaches.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in MutationReportInput) (*mcpsdk.CallToolResult, any, error) {
		job, err := state.mutation.get(in.Job)
		if err != nil {
			return errResult(err), nil, nil
		}

		out, err := reportMutants(state, job, in)
		if err != nil {
			return errResult(err), nil, nil
		}

		return textResult(out), nil, nil
	})

	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name: "mutation_ignore",
		Description: "Mark a mutant as equivalent: it behaves like the original code, so no test can fail for it. It is left out of later runs and scores. Saved with the reason in " + mutation.IgnoreFile +
			", to be committed; delete the entry there to undo. Do not use it for a mutant that a missing test would catch.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in MutationIgnoreInput) (*mcpsdk.CallToolResult, any, error) {
		if strings.TrimSpace(in.Reason) == "" {
			return errResult(errors.New("reason is required")), nil, nil
		}

		state.RLock()
		defer state.RUnlock()

		ws, err := state.GetWorkspace()
		if err != nil {
			return errResult(err), nil, nil
		}

		m, err := state.mutation.ignore(state, in)
		if err != nil {
			return errResult(err), nil, nil
		}

		job, err := state.mutation.get("")
		if err == nil && job.root == ws.RootPath {
			job.run.Ignore(m.ID)
		}

		return textResult(map[string]any{"ignored": m.ID, "file": m.File, "line": m.Line, "saved_in": mutation.IgnoreFile}), nil, nil
	})
}

// ignore saves one entry at a time.
func (j *mutationJobs) ignore(state *MCPServer, in MutationIgnoreInput) (mutation.Mutant, error) {
	j.mu.Lock()
	defer j.mu.Unlock()

	return mutation.Ignore(state.set.Primary(), in.ID, in.Reason)
}

// mutationJobFor finds the job to wait for, or starts one.
func mutationJobFor(state *MCPServer, in MutationRunInput) (*mutationJob, string, error) {
	scope := mutation.Scope{Package: in.Package, File: in.File, Function: in.Function, ChangedSince: in.ChangedSince}

	if in.Job != "" {
		if scope != (mutation.Scope{}) {
			return nil, "", errors.New("give either a job to wait for or a scope to start one")
		}

		job, err := state.mutation.get(in.Job)

		return job, "", err
	}

	if scope == (mutation.Scope{}) {
		return nil, "", errors.New("name a package, file, function or changed_since to limit the run; package ./... stands for the whole workspace")
	}

	if scope.Package == "./..." {
		scope.Package = ""
	}

	root, plan, err := planMutation(state, scope)
	if err != nil {
		return nil, "", err
	}

	if len(plan.Mutants) == 0 {
		return nil, "", fmt.Errorf("no mutants in scope%s", skippedNote(plan.Skipped))
	}

	job, stopped := state.mutation.start(root, plan, mutation.Options{Parallel: max(in.Parallel, 0), OwnTests: in.OwnTestsOnly, Isolate: in.Isolate,
		TestTime: time.Duration(max(in.TestSeconds, 0)) * time.Second})

	return job, stopped, nil
}

// planMutation holds the workspace only until the plan is made.
func planMutation(state *MCPServer, scope mutation.Scope) (string, *mutation.Plan, error) {
	state.RLock()
	defer state.RUnlock()

	ws, err := state.GetWorkspace()
	if err != nil {
		return "", nil, err
	}

	plan, err := mutation.NewPlan(state.set.Primary(), scope)

	return ws.RootPath, plan, err
}

func skippedNote(skipped map[string]string) string {
	for pkg, reason := range skipped {
		return fmt.Sprintf("; %d packages skipped, such as %s: %s", len(skipped), pkg, reason)
	}

	return ""
}

// awaitMutation returns when job is done, after wait, or when the request is
// cancelled, which the job survives. It reports progress if asked to.
func awaitMutation(ctx context.Context, req *mcpsdk.CallToolRequest, job *mutationJob, wait time.Duration) {
	timeout := time.After(wait)
	tick := time.NewTicker(time.Second)

	defer tick.Stop()

	token := req.Params.GetProgressToken()
	last := -1

	for {
		select {
		case <-job.run.Done():
			return
		case <-timeout:
			return
		case <-ctx.Done():
			return
		case <-tick.C:
		}

		if token == nil {
			continue
		}

		report := job.run.Report()

		settled := len(report.Results) - countMutants(report, mutation.Pending)
		if settled == last {
			continue
		}

		last = settled
		_ = req.Session.NotifyProgress(ctx, &mcpsdk.ProgressNotificationParams{
			ProgressToken: token, Message: report.Stage, Progress: float64(settled), Total: float64(len(report.Results)),
		})
	}
}

func countMutants(report *mutation.Report, status mutation.Status) int {
	n := 0

	for _, r := range report.Results {
		if r.Status == status {
			n++
		}
	}

	return n
}

func summarizeMutation(job *mutationJob) *MutationSummary {
	finished := job.done() // before the report, which is final then
	report := job.run.Report()

	out := &MutationSummary{
		Job: job.id, State: "running", Stage: report.Stage, Mutants: len(report.Results), Packages: []MutationPackage{},
		Skipped: report.Skipped, UnusableTests: report.Unusable,
		Next: fmt.Sprintf("call mutation_run with job %q to wait for the rest", job.id),
		Seconds: map[string]float64{
			"generate": seconds(report.Timings.Generate), "switch": seconds(report.Timings.Switch), "build": seconds(report.Timings.Build),
			"baseline": seconds(report.Timings.Baseline), "test": seconds(report.Timings.Test),
		},
	}

	if finished {
		out.State, out.Stage = "done", ""
		out.Next = "call mutation_report for the first surviving mutant"

		if countMutants(report, mutation.Survived) == 0 {
			out.Next = "no mutant survived"
			if countMutants(report, mutation.Undecided) > 0 {
				out.Next += "; run the undecided ones again with a higher test_seconds"
			}

			if countMutants(report, mutation.Uncovered) > 0 {
				out.Next += "; call mutation_report with status uncovered for code no test reaches"
			}
		}
	}

	if report.Err != nil {
		out.State, out.Error = "failed", report.Err.Error()
		out.Next = "start a new job; mutation_report has what was found so far"
	}

	for _, s := range report.Summaries() {
		pkg := MutationPackage{Package: s.Package, Counts: s.Counts}

		score, ok := s.Score()
		if ok && s.Counts[mutation.Pending] == 0 {
			score = math.Round(score*10) / 10
			pkg.Score = &score
		}

		out.Packages = append(out.Packages, pkg)
	}

	return out
}

func seconds(d time.Duration) float64 { return math.Round(d.Seconds()*100) / 100 }

func reportMutants(state *MCPServer, job *mutationJob, in MutationReportInput) (map[string]any, error) {
	status := mutation.Status(cmp.Or(in.Status, string(mutation.Survived)))

	valid := []mutation.Status{
		mutation.Survived, mutation.Undecided, mutation.Uncovered, mutation.Killed, mutation.TimedOut, mutation.Unsupported, mutation.Equivalent, mutation.Pending,
	}
	if !slices.Contains(valid, status) {
		return nil, fmt.Errorf("unknown status %q, want one of %q", in.Status, valid)
	}

	importPath, known := in.Package, in.Package == ""

	if in.Package != "" {
		unlock := state.readLock()
		defer unlock()

		ws, err := state.GetWorkspace()
		if err == nil && ws.Packages[types.ResolvePackagePath(ws, in.Package)] != nil {
			importPath, known = ws.Packages[types.ResolvePackagePath(ws, in.Package)].ImportPath, true
		}

		unlock()
	}

	finished := job.done()
	report := job.run.Report()

	if !known && !slices.ContainsFunc(report.Results, func(r mutation.Result) bool { return r.Package == importPath }) {
		return nil, fmt.Errorf("package %q is not in the workspace or among the mutants of %s", in.Package, job.id)
	}

	var found []mutation.Result

	for _, r := range report.Results {
		if r.Status == status && (importPath == "" || r.Package == importPath) && (in.File == "" || r.File == in.File) &&
			(in.Function == "" || r.Func == in.Function) {
			found = append(found, r)
		}
	}

	from := min(max(in.Offset, 0), len(found))
	to := min(from+min(cmp.Or(max(in.Limit, 0), 1), maxReportMutants), len(found))

	mutants := make([]MutantInfo, 0, to-from)
	for _, r := range found[from:to] {
		mutants = append(mutants, mutantInfo(r))
	}

	out := map[string]any{
		"job": job.id, "mutants": mutants, "total": len(found), "remaining": len(found) - to,
	}
	if !finished {
		out["pending"] = countMutants(report, mutation.Pending)
	}

	return out, nil
}

func mutantInfo(r mutation.Result) MutantInfo {
	shown := min(len(r.Tests), maxMutantTests)

	return MutantInfo{
		ID: r.ID, Status: r.Status, File: r.File, Line: r.Line, Column: r.Column, Function: r.Func, Operator: r.Operator,
		Original: shorten(r.Original), Mutated: shorten(r.Mutated), KilledBy: r.KilledBy,
		Tests: r.Tests[:shown], MoreTests: len(r.Tests) - shown, TestsNotRun: r.Unrun, LeavesUnused: r.LeavesUnused,
	}
}

func shorten(code string) string {
	if len(code) <= maxMutantCode {
		return code
	}

	return strings.ToValidUTF8(code[:maxMutantCode], "") + " …"
}
