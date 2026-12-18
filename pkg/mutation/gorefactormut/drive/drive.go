// Package drive runs the tests of an instrumented test binary as a Plan says.
// The mutation runner adds a copy of it to the module under test.
package drive

import (
	"encoding/json"
	"os"
	"runtime/metrics"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mamaar/gorefactor/pkg/mutation/gorefactormut"
)

var tests = make(map[string]func(*testing.T))

// Register makes a test known by name.
func Register(name string, test func(*testing.T)) { tests[name] = test }

// Run carries out the plan that the environment names.
func Run(t *testing.T) {
	t.Helper()

	path := os.Getenv(gorefactormut.PlanEnv)
	if path == "" {
		t.Skip("no mutation plan")
	}

	// The plan is not for the processes that tests start.
	_ = os.Unsetenv(gorefactormut.PlanEnv)

	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	var plan gorefactormut.Plan

	err = json.Unmarshal(content, &plan)
	if err != nil {
		t.Fatal(err)
	}

	events, err := os.OpenFile(plan.Events, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}

	d := &driver{t: t, events: events, maxMemory: plan.MaxMemory, parent: os.Getppid()}
	go d.watch()

	d.emit(gorefactormut.Event{Kind: gorefactormut.Started, Reached: gorefactormut.TakeReached()})

	for _, name := range plan.Record {
		d.record(name, plan.RecordTimeout)
	}

	for _, trial := range plan.Trials {
		if !d.try(trial, plan.Fresh) {
			return
		}
	}
}

type driver struct {
	t         *testing.T
	mu        sync.Mutex
	events    *os.File
	deadline  atomic.Int64 // in Unix nanoseconds, 0 while nothing runs
	maxMemory uint64
	parent    int
}

func (d *driver) emit(e gorefactormut.Event) {
	line, err := json.Marshal(e)
	if err != nil {
		panic(err)
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	_, err = d.events.Write(append(line, '\n'))
	if err != nil {
		panic(err)
	}
}

// watch ends the process when a test overstays or grows too large, which no
// test can be made to do itself, or when the runner is gone.
func (d *driver) watch() {
	memory := []metrics.Sample{{Name: "/memory/classes/total:bytes"}}

	for range time.Tick(20 * time.Millisecond) {
		if os.Getppid() != d.parent {
			os.Exit(1)
		}

		metrics.Read(memory)

		deadline := d.deadline.Load()
		if deadline != 0 && (time.Now().UnixNano() > deadline || memory[0].Value.Uint64() > d.maxMemory) {
			d.emit(gorefactormut.Event{Kind: gorefactormut.Stopped})
			os.Exit(1)
		}
	}
}

func (d *driver) allow(limit time.Duration) { d.deadline.Store(time.Now().Add(limit).UnixNano()) }

func (d *driver) record(name string, limit time.Duration) {
	d.emit(gorefactormut.Event{Kind: gorefactormut.Running, Test: name})
	d.allow(limit)
	gorefactormut.Set(gorefactormut.Recording)

	start := time.Now()
	passed := d.test("baseline", name)
	took := time.Since(start)

	gorefactormut.Set(0)
	d.deadline.Store(0)
	d.emit(gorefactormut.Event{
		Kind: gorefactormut.Recorded, Test: name, Passed: passed, Duration: took, Reached: gorefactormut.TakeReached(),
	})
}

// try runs a trial and reports whether the process is fit for another one.
func (d *driver) try(trial gorefactormut.Trial, fresh bool) bool {
	id := strconv.Itoa(int(trial.ID))
	tried := gorefactormut.Event{Kind: gorefactormut.Tried, ID: trial.ID}

	d.allow(trial.Timeout)

	// Tests that start their own binary again hand the mutant on.
	_ = os.Setenv(gorefactormut.Env, id)

	gorefactormut.Set(trial.ID)

	for _, name := range trial.Tests {
		d.emit(gorefactormut.Event{Kind: gorefactormut.Trying, ID: trial.ID, Test: name})

		if !d.test("m"+id, name) {
			tried.Test = name
			break
		}
	}

	tried.Hit = gorefactormut.Hit()

	gorefactormut.Set(0)

	_ = os.Unsetenv(gorefactormut.Env)

	if tried.Test != "" && !fresh {
		d.allow(trial.Timeout)
		tried.Dirty = !d.test("check", tried.Test)
	}

	d.deadline.Store(0)
	d.emit(tried)

	return !tried.Dirty
}

// test runs a test, the parallel ones to their end, and reports whether it passed.
func (d *driver) test(group, name string) bool {
	return d.t.Run(group, func(t *testing.T) {
		t.Run(name, func(t *testing.T) {
			defer func() {
				r := recover()
				if r != nil {
					t.Errorf("panic: %v", r)
				}
			}()

			tests[name](t)
		})
	})
}
