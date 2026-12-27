package a

import (
	"bytes"
	"flag"
	"image"
	"image/draw"
	"log"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
)

type box struct {
	xs, ys []int
	arr    [3]int
}

type value struct{}

func (value) Equal(value) bool { return true }
func (value) Eq(value) bool    { return true }

func text() string       { return "" }
func numbers() []int     { return nil }
func same(s []int) []int { return s }

var spare []int

var rows0 = new([]int)

func appends(x, y []int, p, q *box, k int, m map[int][]int, rows [][]int) {
	p.xs = append(p.ys, 1)           // want `appendAssign: append result not assigned to the same slice`
	p.xs = append(q.xs, 1)           // want `appendAssign`
	p.xs = append(p.ys[:0], 1)       // want `appendAssign`
	m[k] = append(m[k+1], 1)         // want `appendAssign`
	z := append(x, 1)                // want `appendAssign`
	x = append(spare, 1)             // want `appendAssign`
	x = append(rows[0], 1)           // want `appendAssign`
	x = append(y[:len(y):len(y)], 1) // want `appendAssign`

	p.xs = append(p.xs, 1)
	p.xs = append(p.xs[:k], 1)
	x = append(x[:0], 1)
	x = append(append(y, 1), 2)
	x = append(same(y), 1)
	x = append([]int(nil), y...)
	x = append([]int{}, y...)
	x = append(p.arr[:k], 1)
	_ = append(y, 1)
	*rows0 = append((*rows0), 1)
	p.xs = append((p.xs), 1)
	m[k] = append(spare, 1)
	x = append(spare, x...)
	x = append(spare, x[k:]...)
	var w = append(y, 1)
	_, _ = z, w
}

func order(s string, b []byte, names []string) {
	_ = strings.HasPrefix("#", s)        // want `argOrder: "#" and s arguments order looks reversed`
	_ = strings.Contains(":", names[0])  // want `argOrder`
	_ = strings.Split("/", s[1:])        // want `argOrder`
	_ = bytes.HasPrefix([]byte("#"), b)  // want `argOrder`
	_ = bytes.TrimSuffix([]byte{'a'}, b) // want `argOrder`
	_ = strings.HasPrefix(s, "#")
	_ = strings.TrimSuffix("x", "y")
	_ = strings.TrimLeft("0", s)
	_ = strings.Index(",", s)
	const sep = "://"
	_ = strings.Contains(sep, s)
	_ = bytes.HasPrefix([]byte(sep), b)
}

func badCalls(s string, b []byte, parts []string, x []int) {
	const none = 0
	_ = strings.Replace(s, "a", "b", 0)    // want `badCall: suspicious arg 0, probably meant -1`
	_ = strings.Replace(s, "a", "b", none) // want `badCall`
	_ = strings.SplitN(s, ",", 0)          // want `badCall`
	_ = bytes.SplitN(b, []byte(s), 0)      // want `badCall`
	x = append(x)                          // want `badCall: no-op append call`
	_ = filepath.Join(s)                   // want `badCall: suspicious Join on 1 argument`
	_ = filepath.Join(parts...)
	_ = filepath.Join(s, "a")
	_ = strings.Replace(s, "a", "b", 1)
}

func duplicatedArgs(a []byte, s string, x []int, f float64, v value, tm time.Time, d draw.Image, m *sync.Map) {
	copy(x, x)                                           // want `dupArg: suspicious duplicated args in copy\(x, x\)`
	_ = bytes.Equal(a, a)                                // want `dupArg`
	_ = strings.Contains(s, s)                           // want `dupArg`
	_ = strings.Replace(s, "a", "a", 1)                  // want `dupArg`
	_ = strings.ReplaceAll(s, "a", "a")                  // want `dupArg`
	_ = math.Max(float64(x[0]), float64(x[0]))           // want `dupArg`
	_ = slices.Equal(x, x)                               // want `dupArg`
	_ = reflect.DeepEqual(f, f)                          // want `dupArg`
	_ = v.Equal(v)                                       // want `dupArg: suspicious method call with the same argument and receiver`
	_ = tm.Equal(tm)                                     // want `dupArg`
	draw.Draw(d, d.Bounds(), d, image.Point{}, draw.Src) // want `dupArg`

	_ = v.Eq(v)
	_ = tm.Before(tm)
	_ = strings.Contains(text(), text())
	copy(numbers(), numbers())
	_ = strings.TrimPrefix(s, s)
	_ = strings.ContainsAny(s, s)
	_ = strings.Replace(s, "a", "b", 1)
}

func flags(name *string, v *int) {
	_ = *flag.Bool("b", false, "")  // want `flagDeref: immediate deref in \*flag.Bool\("b", false, ""\) is most likely an error; consider using flag.BoolVar`
	_ = *flag.String(" s ", "", "") // want `flagDeref` `flagName: flag name " s " contains whitespace`
	_ = flag.Int("-x", 0, "")       // want `flagName: flag name "-x" should not start with a hyphen`
	flag.IntVar(v, "a=b", 0, "")    // want `flagName: flag name "a=b" should not contain '='`
	flag.IntVar(v, "", 0, "")       // want `flagName: empty flag name`
	flag.Func("a b", "", nil)
	set := flag.NewFlagSet("x", 0)
	_ = *set.Bool("-q", false, "")
}

func deferred() {
	defer println("one")
	defer println("two")
	log.Fatal("x") // want `exitAfterDefer: log.Fatal will exit, and .defer println\("two"\). will not run`
	os.Exit(1)
}

func deferredLiteral(c bool) {
	if c {
		os.Exit(1)
	}
	defer func() { recover() }()
	for c {
		os.Exit(1) // want `exitAfterDefer: os.Exit will exit, and .defer func\(\)\{...\}\(...\). will not run`
	}
}

func deferredElsewhere() {
	func() { defer println() }()
	log.Fatalln("x")
}

func exitInLiteral() {
	f := func() {
		defer println()
		os.Exit(1)
	}
	defer f()
	func() { os.Exit(1) }()
	log.Panic("x")
	log.Default().Fatal("x")
}

func patterns(p string) {
	const c = "a"
	_, _ = regexp.Compile("a" + "b") // want `regexpMust: for const patterns like "a" \+ "b", use regexp.MustCompile`
	_, _ = regexp.CompilePOSIX(c)    // want `regexpMust: for const patterns like c, use regexp.MustCompilePOSIX`
	_, _ = regexp.Compile(p)
}

func wrappers(wg sync.WaitGroup, shared *sync.WaitGroup, s, sep string, b []byte, buf bytes.Buffer, d draw.Image) {
	wg.Add(-1)                                                                              // want `wrapperFunc: use WaitGroup.Done method in .wg.Add\(-1\).`
	shared.Add(-1)                                                                          // want `wrapperFunc`
	buf.Truncate(0)                                                                         // want `wrapperFunc: use Buffer.Reset`
	_ = strings.Replace(s, "a", "b", -1)                                                    // want `wrapperFunc: use strings.ReplaceAll`
	_ = strings.SplitN(s, sep, -1)                                                          // want `wrapperFunc: use strings.Split `
	_ = strings.Map(unicode.ToUpper, s)                                                     // want `wrapperFunc: use strings.ToUpper`
	_ = bytes.TrimFunc(b, unicode.IsSpace)                                                  // want `wrapperFunc: use bytes.TrimSpace`
	_ = strings.Index(s, sep) >= 0                                                          // want `wrapperFunc: suggestion: strings.Contains\(s, sep\)`
	_ = bytes.IndexRune(b, 'a') != -1                                                       // want `wrapperFunc: suggestion: bytes.ContainsRune`
	_ = http.HandlerFunc(http.NotFound)                                                     // want `wrapperFunc: use http.NotFoundHandler`
	draw.DrawMask(d, d.Bounds(), image.Opaque, image.Point{}, nil, image.Point{}, draw.Src) // want `wrapperFunc: use draw.Draw `

	wg.Add(-2)
	buf.Truncate(1)
	_ = strings.Index(s, sep) == -1
	_ = strings.IndexByte(s, 'a') >= 0
}

func cuts(s, sep string) (a, b string) {
	i := strings.Index(s, ":") // want `wrapperFunc: suggestion: a, b, _ = strings.Cut\(s, ":"\)`
	a = s[:i]                  // want `offBy1: Index\(\) can return -1; maybe you wanted to do s\[:i\+1\]`
	b = s[i+1:]

	j := strings.Index(s, "=") // want `wrapperFunc: suggestion: a, b, _ = strings.Cut\(s, "="\)`
	a, b = s[:j], s[j+1:]

	if k := strings.Index(s, " "); k >= 0 { // want `wrapperFunc: suggestion: if a, b, ok = strings.Cut\(s, " "\); ok`
		a, b = s[:k], s[k+1:]
	}

	if k := strings.Index(s, " "); k != -1 { // want `wrapperFunc`
		a = s[:k]
		b = s[k+1:]
	}

	if k := strings.Index(s, " "); k < 0 {
		a, b = s[:k], s[k+1:]
	}

	l := strings.Index(s, sep)
	a, b = s[:l], s[l+len(sep):]

	m := strings.Index(s, "ab")
	a, b = s[:m], s[m+1:]

	return
}

func offByOne(xs []int, s string, b []byte, m map[int]int) {
	_ = xs[len(xs)]                     // want `offBy1: index expr always panics; maybe you wanted xs\[len\(xs\)-1\]\?`
	_ = s[strings.Index(s, "a"):]       // want `offBy1: Index\(\) can return -1; maybe you wanted to do Index\(\)\+1`
	_ = b[:bytes.Index(b, []byte("a"))] // want `offBy1`
	i := strings.Index(s, "a")
	_ = s[i:] // want `offBy1: Index\(\) can return -1; maybe you wanted to do s\[i\+1:\]`
	_ = m[len(m)]
	_ = s[1:strings.Index(s, "a")]
	_ = s[strings.LastIndex(s, "a"):]
	_ = xs[len(xs)-1]
	j := strings.Index(s, "a")
	println()
	_ = s[:j]
}

func two() (float64, float64)             { return 0, 0 }
func four() (string, string, string, int) { return "", "", "", 0 }
func pairOf() (string, string)            { return "", "" }
func grown() ([]int, int)                 { return nil, 0 }

// One call can give all the arguments of another.
func spread(s string) {
	_ = math.Max(two())
	_ = strings.Replace(four())
	_ = append(grown())
	_ = strings.Index(pairOf()) >= 0
	i := strings.Index(pairOf())
	_ = s[:i]
	_ = s[strings.Index(pairOf()):]
}
