package mutation

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mamaar/gorefactor/pkg/mutation/gorefactormut"
)

const (
	recordTimeout = 2 * time.Minute // of one test with no mutant on
	// maxMemory is what one test process may use. Too low for tests that need
	// more on their own, which then count as unusable.
	maxMemory = 2 << 30
	// batchTime is how long the trials sharing a process are expected to take.
	batchTime = 4 * time.Second
	// maxDirty is the number of mutants that may spoil a process for the next
	// ones before every mutant of the suite gets its own.
	maxDirty = 20
)

// prepared is a suite with its test binary and what its tests do without a mutant.
type prepared struct {
	*suite

	binary   string
	took     map[string]time.Duration // by test; only those that pass
	reached  map[int32][]string       // the tests that reach each mutant
	initial  map[int32]bool           // mutants reached while packages initialize
	dirtied  atomic.Int32
	isolated bool
}

// writeOverlay writes the sources that replace or join those of the module.
func (r *Run) writeOverlay() error {
	i := 0
	write := func(files map[string][]byte) (map[string]string, error) {
		replace := make(map[string]string)

		for path, content := range files {
			i++
			replace[path] = filepath.Join(r.work, fmt.Sprintf("%d.go", i))

			err := os.WriteFile(replace[path], content, 0o600)
			if err != nil {
				return nil, err
			}
		}

		return replace, nil
	}

	replace, err := write(r.plan.files)
	if err != nil {
		return fmt.Errorf("overlay: %w", err)
	}

	for _, s := range r.plan.suites {
		tests, err := write(s.files)
		if err != nil {
			return fmt.Errorf("overlay: %w", err)
		}

		maps.Copy(replace, tests)
	}

	content, err := json.Marshal(map[string]any{"Replace": replace})
	if err != nil {
		return fmt.Errorf("overlay: %w", err)
	}

	err = os.WriteFile(filepath.Join(r.work, "overlay.json"), content, 0o600)
	if err != nil {
		return fmt.Errorf("overlay: %w", err)
	}

	return nil
}

// build compiles the test binary of s. It is not vetted, as go vet cannot
// enter a folder that only the overlay has.
func (r *Run) build(ctx context.Context, s *suite) (*prepared, error) {
	binary := filepath.Join(r.work, strings.ReplaceAll(s.name, "/", "_")+".test")
	args := slices.Concat([]string{"test", "-c", "-vet=off", "-overlay", filepath.Join(r.work, "overlay.json"), "-o", binary}, r.plan.flags, []string{"."})

	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = s.dir

	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("build the tests: %w: %s", err, tail(out))
	}

	return &prepared{
		suite: s, binary: binary, took: make(map[string]time.Duration), reached: make(map[int32][]string), initial: make(map[int32]bool),
		isolated: r.opts.Isolate,
	}, nil
}

// tail returns the end of what a command printed.
func tail(out []byte) string {
	out = bytes.TrimSpace(out)
	if len(out) > 2000 {
		out = out[len(out)-2000:]
	}

	return string(out)
}

// tailWriter keeps the end of what is written to it.
type tailWriter struct{ kept []byte }

func (w *tailWriter) Write(p []byte) (int, error) {
	w.kept = append(w.kept, p...)
	if len(w.kept) > 1<<16 {
		w.kept = slices.Clone(w.kept[len(w.kept)-4096:])
	}

	return len(p), nil
}

// process runs the test binary of p for plan and returns the steps it took.
// How it ended is for the events to tell; the output is for error messages.
func (r *Run) process(ctx context.Context, p *prepared, plan gorefactormut.Plan, mutant int32) ([]gorefactormut.Event, string, error) {
	select {
	case r.slot <- struct{}{}:
	case <-ctx.Done():
		return nil, "", context.Cause(ctx)
	}

	defer func() { <-r.slot }()

	dir, err := os.MkdirTemp(r.work, "p")
	if err != nil {
		return nil, "", fmt.Errorf("start the tests: %w", err)
	}

	// Files the tests had no chance to remove go with it.
	defer func() { _ = os.RemoveAll(dir) }()

	plan.Events = filepath.Join(dir, "events")
	plan.MaxMemory = maxMemory

	limit := time.Minute + time.Duration(len(plan.Record))*plan.RecordTimeout
	for _, trial := range plan.Trials {
		limit += 2 * trial.Timeout
	}

	content, err := json.Marshal(plan)
	if err != nil {
		return nil, "", fmt.Errorf("start the tests: %w", err)
	}

	planFile, tmp := filepath.Join(dir, "plan"), filepath.Join(dir, "tmp")

	err = errors.Join(os.WriteFile(planFile, content, 0o600), os.WriteFile(plan.Events, nil, 0o600), os.Mkdir(tmp, 0o700))
	if err != nil {
		return nil, "", fmt.Errorf("start the tests: %w", err)
	}

	// The process ends itself in time; this is for when it cannot.
	limited, cancel := context.WithTimeout(ctx, limit)
	defer cancel()

	var out tailWriter

	cmd := exec.CommandContext(limited, p.binary, "-test.run=^TestGorefactorMutants$", "-test.timeout=0")
	cmd.Dir = p.dir
	cmd.Stdout, cmd.Stderr = &out, &out
	cmd.WaitDelay = time.Second // children may hold on to the output

	cmd.Env = append(os.Environ(), "TMPDIR="+tmp, "GOMAXPROCS=2",
		gorefactormut.PlanEnv+"="+planFile, fmt.Sprintf("%s=%d", gorefactormut.Env, mutant))
	runGroup(cmd)

	if ctx.Err() != nil {
		return nil, "", context.Cause(ctx)
	}

	content, err = os.ReadFile(plan.Events)
	if err != nil {
		return nil, "", fmt.Errorf("read the steps of the tests: %w", err)
	}

	var events []gorefactormut.Event

	for dec := json.NewDecoder(bytes.NewReader(content)); dec.More(); {
		var e gorefactormut.Event

		err := dec.Decode(&e)
		if err != nil {
			break // cut off when the process was killed
		}

		events = append(events, e)
	}

	return events, tail(out.kept), nil
}

// baseline runs every test of p with no mutant on.
func (r *Run) baseline(ctx context.Context, p *prepared) error {
	shards := min(r.opts.Parallel, (len(p.tests)+7)/8)
	split := make([][]string, shards)

	for i, test := range p.tests {
		split[i%shards] = append(split[i%shards], test)
	}

	var (
		mu   sync.Mutex
		errs []error
	)

	each(split, shards, func(tests []string) {
		err := r.record(ctx, p, tests, &mu)

		mu.Lock()
		defer mu.Unlock()

		errs = append(errs, err)
	})

	return errors.Join(errs...)
}

// record runs tests in as many processes as it takes: one that ends early is
// followed by one for the tests after the one that ended it. Code that runs
// once per process counts as reached by the first test to need it only.
func (r *Run) record(ctx context.Context, p *prepared, tests []string, mu *sync.Mutex) error {
	for len(tests) > 0 {
		events, out, err := r.process(ctx, p, gorefactormut.Plan{Record: tests, RecordTimeout: recordTimeout}, gorefactormut.Recording)
		if err != nil {
			return err
		}

		ran := 0

		mu.Lock()

		for _, e := range events {
			switch e.Kind {
			case gorefactormut.Started:
				for _, id := range e.Reached {
					p.initial[id] = true
				}
			case gorefactormut.Running:
				ran++
			case gorefactormut.Recorded:
				if !e.Passed {
					continue
				}

				p.took[e.Test] = e.Duration
				for _, id := range e.Reached {
					p.reached[id] = append(p.reached[id], e.Test)
				}
			}
		}

		for _, test := range tests[:ran] {
			_, passed := p.took[test]
			if !passed {
				r.unusable(p.name + ":" + test)
			}
		}

		mu.Unlock()

		if ran == 0 {
			return fmt.Errorf("the tests do not start: %s", out)
		}

		tests = tests[ran:]
	}

	return nil
}

func (r *Run) unusable(test string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.report.Unusable = append(r.report.Unusable, test)
}

// job is the trial of a mutant by one suite.
type job struct {
	index int // of the result
	trial gorefactormut.Trial
	time  time.Duration // the tests are expected to take
	alone bool          // needs a process of its own
}

// try runs the tests of p against the mutants at indices that they reach.
func (r *Run) try(ctx context.Context, p *prepared, indices []int) {
	var (
		batches [][]job
		last    time.Duration
	)

	// Enough batches that one full of endless loops does not keep the others waiting.
	size := len(indices)/(8*r.opts.Parallel) + 1

	for _, i := range indices {
		j, ok := r.job(p, i)

		switch {
		case !ok:
		case j.alone:
			batches = append([][]job{{j}}, batches...)
		case last == 0 || last+j.time > batchTime || len(batches[len(batches)-1]) >= size:
			batches = append(batches, []job{j})
			last = j.time
		default:
			batches[len(batches)-1] = append(batches[len(batches)-1], j)
			last += j.time
		}
	}

	var retries sync.WaitGroup

	each(batches, r.opts.Parallel, func(jobs []job) {
		if jobs[0].alone {
			r.alone(ctx, p, jobs[0])
			return
		}

		r.together(ctx, p, jobs, func(j job) { retries.Go(func() { r.alone(ctx, p, j) }) })
	})

	retries.Wait()
}

// job returns what to run for the mutant at index, and false if no test of p
// reaches it.
func (r *Run) job(p *prepared, index int) (job, bool) {
	id := int32(index + 1)
	tests := p.reached[id]
	alone := p.isolated

	if p.initial[id] {
		// What runs once, before any test, can matter to all of them.
		tests = slices.Collect(maps.Keys(p.took))
		alone = true
	}

	if len(tests) == 0 {
		return job{}, false
	}

	tests = slices.SortedFunc(slices.Values(tests), func(a, b string) int {
		return cmp.Or(cmp.Compare(p.took[a], p.took[b]), cmp.Compare(a, b))
	})

	names := make([]string, len(tests))
	for i, test := range tests {
		names[i] = p.name + ":" + test
	}

	total, n := time.Duration(0), 0
	for n < len(tests) && (n == 0 || total+p.took[tests[n]] <= r.opts.TestTime) {
		total += p.took[tests[n]]
		n++
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	result := &r.report.Results[index]
	result.Tests = append(result.Tests, names...)
	result.Unrun += len(tests) - n

	// The floor is for the noise of a busy machine.
	timeout := time.Second + 5*total

	return job{index: index, trial: gorefactormut.Trial{ID: id, Tests: tests[:n], Timeout: timeout}, time: total + time.Millisecond, alone: alone}, true
}

// together tries jobs one after the other in one process. A mutant that ends
// it, or whose outcome may be due to an earlier one, goes to retry.
func (r *Run) together(ctx context.Context, p *prepared, jobs []job, retry func(job)) {
	for len(jobs) > 0 && ctx.Err() == nil {
		if p.dirtied.Load() >= maxDirty {
			for _, j := range jobs {
				retry(j)
			}

			return
		}

		trials := make([]gorefactormut.Trial, len(jobs))
		for i, j := range jobs {
			trials[i] = j.trial
		}

		events, _, err := r.process(ctx, p, gorefactormut.Plan{Trials: trials}, 0)
		if err != nil {
			r.fail(err)
			return
		}

		next := 0

		for _, e := range events {
			if e.Kind != gorefactormut.Tried {
				continue
			}

			j := jobs[next]
			next++

			switch {
			case e.Dirty:
				p.dirtied.Add(1)
				retry(j)
			case e.Test != "":
				r.settle(p, j, Killed, e.Test)
			case e.Hit:
				r.settle(p, j, Survived, "")
			default:
				retry(j) // the code ran for an earlier mutant and does not run again
			}
		}

		// The process ended in the middle of a trial, or before the first.
		if next < len(jobs) && !endedDirty(events) {
			retry(jobs[next])

			next++
		}

		jobs = jobs[next:]
	}
}

func endedDirty(events []gorefactormut.Event) bool {
	return len(events) > 0 && events[len(events)-1].Dirty
}

// alone tries a mutant in a process of its own, where it is on from the start.
func (r *Run) alone(ctx context.Context, p *prepared, j job) {
	events, _, err := r.process(ctx, p, gorefactormut.Plan{Trials: []gorefactormut.Trial{j.trial}, Fresh: true}, j.trial.ID)
	if err != nil {
		r.fail(err)
		return
	}

	test := ""

	for _, e := range events {
		switch e.Kind {
		case gorefactormut.Trying:
			test = e.Test
		case gorefactormut.Stopped:
			r.settle(p, j, TimedOut, test)
			return
		case gorefactormut.Tried:
			if e.Test == "" {
				r.settle(p, j, Survived, "")
			} else {
				r.settle(p, j, Killed, e.Test)
			}

			return
		}
	}

	r.settle(p, j, Killed, test) // it took the process down
}

func (r *Run) settle(p *prepared, j job, status Status, test string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	result := &r.report.Results[j.index]
	if result.Status == Equivalent {
		return // ignored since the run started
	}

	if status == Survived && result.Unrun > 0 {
		status = Undecided
	}

	result.Status = status

	if test != "" {
		result.KilledBy = p.name + ":" + test
	}
}
