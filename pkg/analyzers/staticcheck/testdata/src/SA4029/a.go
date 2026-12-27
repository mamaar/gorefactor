package a

import "sort"

func f(a []string, b []int, c []float64, d sort.StringSlice) {
	a = sort.StringSlice(a)  // want `does not sort`
	b = sort.IntSlice(b)     // want `does not sort`
	c = sort.Float64Slice(c) // want `does not sort`
	d = sort.StringSlice(a)
	sort.Sort(sort.StringSlice(a))
	sort.Strings(a)
	_, _, _, _ = a, b, c, d
}
