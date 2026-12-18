package lib

import "sync"

func Checked(a, b int) bool { return a < b }

func Unchecked(a, b int) bool { return a > b }

func Unreached(a, b int) bool { return a == b }

func FromOutside(a, b int) bool { return a <= b }

func FromParallel(a, b int) bool { return a != b }

func Countdown(n int) int {
	for n > 0 {
		n -= 1
	}

	return n
}

// Background fails outside the goroutine of the test.
func Background(items []int) int {
	out := make(chan int)

	go func() { out <- items[len(items)-1] }()

	return <-out
}

func Grow(n int) (kept [][]byte) {
	for len(kept) < n {
		kept = append(kept, make([]byte, 1<<20))
	}

	return kept
}

var (
	once  sync.Once
	table []int
)

// Cached runs the code of its mutants in one test of a process only.
func Cached(i int) int {
	once.Do(func() {
		table = append(table, i-i+7)
	})

	return table[0]
}

var limit = 5

// Raise leaves a wrong limit behind when its condition is negated.
func Raise(n int) int {
	if n > 3 {
		limit = n
	}

	return limit
}

var size int

func init() { size = len("abc") + table2() }

func table2() int { return 2 }

func Size() int { return size }
