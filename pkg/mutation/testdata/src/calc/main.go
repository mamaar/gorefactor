package main

import (
	"errors"
	"fmt"
	"runtime"
)

type flag bool

type number interface{ ~int | ~float64 }

var trace []string

func note(s string) bool {
	trace = append(trace, s)
	return s != "" && len(s) < 3
}

func line() int {
	_, _, l, _ := runtime.Caller(1)
	return l
}

func lazy(a, b, c bool) (bool, int) {
	ok := a && note("a") || b &&
		note("b") && c // a comment between

	return ok, line()
}

func named(a, b int) (f flag) {
	f = flag(a < b)
	return f
}

func total[T number](xs ...T) (sum T) {
	for i := 0; i < len(xs) && i < 10; i++ {
		sum += xs[i] + 1 - T(i)
	}

	return sum
}

func shifts(n uint, x uint64) uint64 { return x&(1<<n-1) + 1<<n - 2 }

func fail(n int) error {
	if n > 1 {
		return fmt.Errorf("n is %d", n)
	}

	return nil
}

func chain(n int) (string, error) {
	if n < 0 {
		return "negative", nil
	} else if err := fail(n); err != nil {
		return "", fmt.Errorf("chain: %w", err)
	} else {
		return "fine", nil
	}
}

type counter struct{ n int }

func (c *counter) up(by int) int {
	defer func() { c.n -= 1 }()

	c.n += by

	return c.n
}

func search(grid [][]int, want int) (found int) {
outer:
	for i, row := range grid {
		for j, v := range row {
			if v == 0 {
				continue
			}

			if v == want {
				found = i*10 + j
				break outer
			}
		}

		found--
	}

	return found
}

func classify(n int) string {
	switch {
	case n > 10, n == 7:
		return "big"
	case n < 0:
		panic(errors.New("negative"))
	}

	f := func(m int) string {
		if m != 0 && !(m > 3) {
			return "some"
		}

		return "none"
	}

	return f(n)
}

func main() {
	fmt.Println(lazy(true, true, true))
	fmt.Println(lazy(false, true, false))
	fmt.Println(named(1, 2), named(0, 2), named(2, 2))
	fmt.Println(total(1, 2, 3), total(1.5, 2))
	fmt.Println(shifts(3, 4))

	for _, n := range []int{-1, 0, 1, 2} {
		fmt.Println(chain(n))
	}

	c := &counter{}
	fmt.Println(c.up(2), c.up(3), c.n)
	fmt.Println(search([][]int{{1, 0}, {0, 4}, {4, 5}}, 4), search(nil, 1))
	fmt.Println(classify(11), classify(7), classify(2), classify(5), classify(0))
	fmt.Println(trace)
}
