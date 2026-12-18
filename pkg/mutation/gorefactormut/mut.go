// Package gorefactormut switches mutants on and off in an instrumented
// program. The mutation runner adds a copy of it to the module under test.
package gorefactormut

import (
	"os"
	"strconv"
	"sync/atomic"
)

const (
	// Env names the variable that holds the mutant a process starts with.
	Env = "GOREFACTOR_MUTANT"
	// Recording stands for no mutant, with each switch noting that it was reached.
	Recording = -1
	// MaxID is the highest ID a mutant can have; the lowest is 1.
	MaxID = 1<<20 - 1
)

var (
	active  atomic.Int32
	hit     atomic.Bool
	reached [MaxID + 1]atomic.Bool
)

func init() {
	id, _ := strconv.ParseInt(os.Getenv(Env), 10, 32)
	active.Store(int32(id))
}

// On reports whether the mutant id is active.
func On(id int32) bool {
	a := active.Load()

	if a == id {
		if !hit.Load() {
			hit.Store(true)
		}

		return true
	}

	if a == Recording && !reached[id].Load() {
		reached[id].Store(true)
	}

	return false
}

// Set makes id the active mutant, 0 for none.
func Set(id int32) {
	hit.Store(false)
	active.Store(id)
}

// Hit reports whether the code of a mutant ran since the last Set.
func Hit() bool { return hit.Load() }

// TakeReached returns the mutants whose switches were reached while recording,
// and forgets them.
func TakeReached() []int32 {
	var ids []int32

	for id := range reached {
		if reached[id].Load() {
			reached[id].Store(false)

			ids = append(ids, int32(id))
		}
	}

	return ids
}

// Number is a type with + and - that the generator swaps.
type Number interface {
	~int | ~int8 | ~int16 | ~int32 | ~int64 |
		~uint | ~uint8 | ~uint16 | ~uint32 | ~uint64 | ~uintptr |
		~float32 | ~float64 | ~complex64 | ~complex128
}

// Add returns a + b, or a - b if the mutant id is active.
func Add[N Number](id int32, a, b N) N {
	if On(id) {
		return a - b
	}

	return a + b
}

// Sub returns a - b, or a + b if the mutant id is active.
func Sub[N Number](id int32, a, b N) N {
	if On(id) {
		return a + b
	}

	return a - b
}
