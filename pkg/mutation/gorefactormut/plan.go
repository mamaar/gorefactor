package gorefactormut

import "time"

// PlanEnv names the variable that holds the path of the Plan a test binary
// is to carry out, as JSON.
const PlanEnv = "GOREFACTOR_MUTATION_PLAN"

// Plan is what one process of an instrumented test binary is to do: the
// recordings, then the trials.
type Plan struct {
	Events string // the file to append an Event to, as a line of JSON, for each step

	Record        []string // tests to run with no mutant on, noting the switches they reach
	RecordTimeout time.Duration

	Trials []Trial
	// Fresh is set when the only trial has the process to itself, with its
	// mutant on from the start.
	Fresh bool

	MaxMemory uint64 // bytes the process may get from the system
}

// Trial runs tests with a mutant on until one fails.
type Trial struct {
	ID      int32
	Tests   []string
	Timeout time.Duration
}

// EventKind tells which step an Event reports.
type EventKind string

const (
	Started  EventKind = "started"  // Reached: the switches reached by package initialization
	Running  EventKind = "running"  // Test is about to run
	Recorded EventKind = "recorded" // Test has run
	Trying   EventKind = "trying"   // Test is about to run with ID on
	Tried    EventKind = "tried"    // the trial of ID has ended
	Stopped  EventKind = "stopped"  // the process ends itself: the running test took too much time or memory
)

// Event is a step of a Plan that was taken.
type Event struct {
	Kind     EventKind
	ID       int32         `json:",omitempty"`
	Test     string        `json:",omitempty"` // in Tried, the test that failed
	Passed   bool          `json:",omitempty"`
	Duration time.Duration `json:",omitempty"`
	Reached  []int32       `json:",omitempty"`
	Hit      bool          `json:",omitempty"` // the mutated code ran
	// Dirty is set when the test that failed still does with the mutant off.
	// The process ends then, and the failure proves nothing.
	Dirty bool `json:",omitempty"`
}
