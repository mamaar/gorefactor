package mutation

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"os"
	"runtime"
	"slices"
	"sync"
	"time"
)

// Status is what became of a mutant.
type Status string

const (
	Pending     Status = "pending"
	Killed      Status = "killed"      // a test failed
	TimedOut    Status = "timeout"     // the tests ran on, or took too much memory; counts as noticed
	Survived    Status = "survived"    // every test that reaches it passed
	Undecided   Status = "undecided"   // every test that was run passed, but Result.Unrun were left out
	Uncovered   Status = "uncovered"   // no test reaches it
	Unsupported Status = "unsupported" // it could not be built into a test binary
	Equivalent  Status = "ignored"     // listed in the IgnoreFile
)

// Result is a mutant and what became of it.
type Result struct {
	Mutant

	Status   Status
	KilledBy string // the test that failed or ran on
	// Tests lists the tests that reach the mutant, as "folder:Test". Those of
	// folders that were not needed are missing.
	Tests []string
	// Unrun counts the tests left out because they would have taken too long.
	Unrun int
}

// Options adjusts a run. The zero value is a good default.
type Options struct {
	// Parallel is the number of test processes at a time, half the CPUs if 0.
	Parallel int
	// OwnTests leaves out the tests of other packages, which otherwise get the
	// mutants that a package's own tests do not notice.
	OwnTests bool
	// Isolate gives every mutant a process of its own. Without it mutants share
	// processes, and one may be noticed only for what an earlier one left behind.
	Isolate bool
	// TestTime bounds the time the tests of one folder are expected to take for
	// one mutant, 5 s if 0. The slowest ones are left out, but never all.
	TestTime time.Duration
}

// Report is the state of a run.
type Report struct {
	Results []Result
	Stage   string // what the run is doing, or "done"
	// Skipped maps packages without mutants and folders without a working test
	// binary to the reason.
	Skipped  map[string]string
	Unusable []string // tests that fail with no mutant on, as "folder:Test"
	Timings  Timings
	Err      error // why the run ended early
}

// Timings holds how long each step took.
type Timings struct {
	Generate, Switch, Build, Baseline, Test time.Duration
}

// Run is a plan being carried out.
type Run struct {
	plan *Plan
	opts Options
	work string        // folder of its files
	slot chan struct{} // holds an element for each running test process
	done chan struct{}
	fail context.CancelCauseFunc // ends the run early

	mu     sync.Mutex
	report Report
}

// Start carries out plan in the background until it is done or ctx ends. Tests
// run in their folders in the real tree, with all the rights of this process.
func Start(ctx context.Context, plan *Plan, opts Options) *Run {
	opts.Parallel = cmp.Or(opts.Parallel, max(1, runtime.NumCPU()/2))
	opts.TestTime = cmp.Or(opts.TestTime, 5*time.Second)

	r := &Run{plan: plan, opts: opts, slot: make(chan struct{}, opts.Parallel), done: make(chan struct{})}
	r.report = Report{
		Results: make([]Result, len(plan.Mutants)),
		Skipped: maps.Clone(plan.Skipped),
		Timings: Timings{Generate: plan.Generating, Switch: plan.Switching},
	}

	for i, m := range plan.Mutants {
		r.report.Results[i] = Result{Mutant: m, Status: Pending}
		if plan.unsupported[i] {
			r.report.Results[i].Status = Unsupported
		}

		_, ignored := plan.ignored[m.ID]
		if ignored {
			r.report.Results[i].Status = Equivalent
		}
	}

	go func() {
		defer close(r.done)

		err := r.run(ctx)

		r.mu.Lock()
		defer r.mu.Unlock()

		r.report.Err = err
		r.report.Stage = "done"
	}()

	return r
}

// Done is closed when the run has ended.
func (r *Run) Done() <-chan struct{} { return r.done }

// Report returns the state of the run so far.
func (r *Run) Report() *Report {
	r.mu.Lock()
	defer r.mu.Unlock()

	report := r.report
	report.Results = slices.Clone(report.Results)
	report.Skipped = maps.Clone(report.Skipped)
	report.Unusable = slices.Clone(report.Unusable)

	return &report
}

// Ignore takes the mutant with the given ID out of the results.
func (r *Run) Ignore(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	for i := range r.report.Results {
		if r.report.Results[i].ID == id {
			r.report.Results[i].Status = Equivalent
		}
	}
}

// Summary counts the results of one package.
type Summary struct {
	Package string
	Counts  map[Status]int
}

// Score returns the share of the mutants that tests noticed, in percent.
// Undecided and uncovered ones count as missed, and false is returned if none count.
func (s Summary) Score() (float64, bool) {
	noticed := s.Counts[Killed] + s.Counts[TimedOut]

	total := noticed + s.Counts[Survived] + s.Counts[Undecided] + s.Counts[Uncovered]
	if total == 0 {
		return 0, false
	}

	return 100 * float64(noticed) / float64(total), true
}

// Summaries returns the counts of each package with mutants, by import path.
func (r *Report) Summaries() []Summary {
	counts := make(map[string]map[Status]int)

	for _, res := range r.Results {
		if counts[res.Package] == nil {
			counts[res.Package] = make(map[Status]int)
		}

		counts[res.Package][res.Status]++
	}

	summaries := make([]Summary, 0, len(counts))
	for _, pkg := range slices.Sorted(maps.Keys(counts)) {
		summaries = append(summaries, Summary{Package: pkg, Counts: counts[pkg]})
	}

	return summaries
}

func (r *Run) run(ctx context.Context) error {
	ctx, r.fail = context.WithCancelCause(ctx)
	defer r.fail(nil)

	work, err := os.MkdirTemp("", "gomut")
	if err != nil {
		return fmt.Errorf("run: %w", err)
	}

	defer func() { _ = os.RemoveAll(work) }()

	r.work = work

	err = r.writeOverlay()
	if err != nil {
		return fmt.Errorf("run: %w", err)
	}

	var own, others []*suite

	for _, s := range r.plan.suites {
		if s.uses[s.importPath] {
			own = append(own, s)
		}

		if len(s.uses) > 1 || !s.uses[s.importPath] {
			others = append(others, s)
		}
	}

	prepared := make(map[*suite]*prepared)

	r.prepare(ctx, own, prepared)
	r.round(ctx, own, prepared, func(s *suite, m Mutant) bool { return m.Package == s.importPath })

	if !r.opts.OwnTests {
		// One folder at a time, so that no mutant is tried by two at once.
		r.prepare(ctx, others, prepared)

		for _, s := range others {
			r.round(ctx, []*suite{s}, prepared, func(s *suite, m Mutant) bool { return m.Package != s.importPath && s.uses[m.Package] })
		}
	}

	if ctx.Err() != nil {
		return fmt.Errorf("run: %w", context.Cause(ctx))
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	for i := range r.report.Results {
		if r.report.Results[i].Status == Pending {
			r.report.Results[i].Status = Uncovered
		}
	}

	return nil
}

// open returns the indices of the mutants of interest that no test has noticed.
func (r *Run) open(of func(Mutant) bool) []int {
	r.mu.Lock()
	defer r.mu.Unlock()

	var found []int

	for i, res := range r.report.Results {
		if (res.Status == Pending || res.Status == Survived || res.Status == Undecided) && of(res.Mutant) {
			found = append(found, i)
		}
	}

	return found
}

// prepare builds the suites that still have mutants to try and records what
// their tests reach. A suite that cannot be used gets a nil entry.
func (r *Run) prepare(ctx context.Context, suites []*suite, into map[*suite]*prepared) {
	var wanted []*suite

	for _, s := range suites {
		_, seen := into[s]
		if !seen && len(r.open(func(m Mutant) bool { return s.uses[m.Package] })) > 0 {
			wanted = append(wanted, s)
		}
	}

	r.stage("building", &r.report.Timings.Build, func() {
		each(wanted, 4, func(s *suite) { // the go command runs in parallel by itself
			p, err := r.build(ctx, s)
			if err != nil {
				r.skip(s, err)
			}

			r.mu.Lock()
			into[s] = p
			r.mu.Unlock()
		})
	})

	r.stage("baseline", &r.report.Timings.Baseline, func() {
		each(wanted, len(wanted), func(s *suite) {
			r.mu.Lock()
			p := into[s]
			r.mu.Unlock()

			if p == nil {
				return
			}

			err := r.baseline(ctx, p)
			if err != nil {
				r.skip(s, err)
				r.mu.Lock()
				into[s] = nil
				r.mu.Unlock()
			}
		})
	})
}

// round tries the open mutants that each suite is to take.
func (r *Run) round(ctx context.Context, suites []*suite, ready map[*suite]*prepared, takes func(*suite, Mutant) bool) {
	r.stage("testing", &r.report.Timings.Test, func() {
		each(suites, len(suites), func(s *suite) {
			r.mu.Lock()
			p := ready[s]
			r.mu.Unlock()

			if p != nil {
				r.try(ctx, p, r.open(func(m Mutant) bool { return takes(s, m) }))
			}
		})
	})
}

func (r *Run) skip(s *suite, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.report.Skipped[s.name+" (tests)"] = err.Error()
}

// stage runs do and adds the time it takes to spent.
func (r *Run) stage(name string, spent *time.Duration, do func()) {
	r.mu.Lock()
	r.report.Stage = name
	r.mu.Unlock()

	start := time.Now()

	do()

	r.mu.Lock()
	defer r.mu.Unlock()

	*spent += time.Since(start)
}

// each calls do for every item, for at most limit of them at a time.
func each[T any](items []T, limit int, do func(T)) {
	var wg sync.WaitGroup

	running := make(chan struct{}, max(1, limit))

	for _, item := range items {
		running <- struct{}{}

		wg.Go(func() {
			defer func() { <-running }()

			do(item)
		})
	}

	wg.Wait()
}
