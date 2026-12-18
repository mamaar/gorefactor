package refactor

import (
	"fmt"
	"path/filepath"
	"reflect"
	"testing"
)

func TestSameArgumentsAcrossConfigs(t *testing.T) {
	eng, _ := loadConfigsEngine(t, map[string]string{
		"p/p.go": `package p

const Limit = 3

type Doer interface{ Do(n int) int }

type T struct{}

func (T) Do(n int) int { return n }

func (T) Own(n int) int { return n }

func Same(a, b int) int { return a + b }

func Once(a int) int { return a }

func Value(a int) int { return a }

func Unread(a int) {}

func Recursive(a int, deep bool) int {
	if deep {
		return Recursive(a-1, deep)
	}

	return a
}

func Nil(err error) error { return err }

func Two() (int, int) { return 1, 2 }

func Spread(a, b int) int { return a + b }

func Variadic(a ...int) int { return len(a) }

func Ported(a int) int { return a }

func Mentioned(a int) int { return a }

func Changed(a int, s string) string {
	if a == 0 {
		return s
	}

	s += "x"

	return Changed(a-1, s)
}

func Typed(v any) any { return v }
`,
		"q/q.go": `package q

import "example.com/threadtest/p"

func use(d p.Doer) {
	p.Same(1, 3)
	p.Same(2, p.Limit)
	p.Once(1)
	p.Value(1)
	p.Value(1)
	_ = p.Value
	p.Unread(1)
	p.Unread(1)
	p.Recursive(1, true)
	p.Recursive(2, true)
	p.Nil(nil)
	p.Nil(nil)
	p.Spread(p.Two())
	p.Spread(1, 2)
	p.Variadic(1)
	p.Variadic(1)
	p.Ported(1)
	p.Ported(1)
	p.Mentioned(1)
	p.Mentioned(1)
	p.T{}.Do(1)
	p.T{}.Do(1)
	p.T{}.Own(1)
	p.T{}.Own(1)
	p.T.Own(p.T{}, 1)
	p.Changed(1, "a")
	p.Changed(2, "a")
	p.Typed(1)
	p.Typed(int64(1))
}

func local() {
	one := func(p p.T) { p.Own(1) }
	one(p.T{})
}
`,
		"q/q_windows.go": "package q\n\nimport \"example.com/threadtest/p\"\n\nfunc win() { p.Ported(2) }\n",
		"q/ignored.go":   "//go:build ignore\n\npackage main\n\nimport \"example.com/threadtest/p\"\n\nfunc main() { p.Mentioned(7) }\n",
	})

	findings, err := eng.SameArgumentsAcrossConfigs()
	if err != nil {
		t.Fatal(err)
	}

	var got []string
	for _, f := range findings {
		got = append(got, fmt.Sprintf("%s %s=%s %d", f.Function, f.Param, f.Value, f.CallSites))
	}

	want := []string{"Same b=3 2", "Recursive deep=true 2", "Nil err=nil 2"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestSoleImplementationsAcrossConfigs(t *testing.T) {
	eng, _ := loadConfigsEngine(t, map[string]string{
		"p/p.go": `package p

type Elsewhere interface{ A() }

type Inside interface{ B() }

type Faked interface{ C() }

type Ported interface{ D() }

type Two interface{ E() }

type Standard interface{ Write(b []byte) (int, error) }

type Generic[T any] interface{ F() T }

type GenericImpl interface{ G() }

type Number interface{ ~int | ~float64 }

type Any interface{}

type Asserted interface{ H() }

type Unused interface{ A() }

type sealed interface{ i() }

type T struct{}

func (*T) A() {}
func (T) B()  {}
func (T) C()  {}
func (T) D()  {}
func (T) E()  {}
func (T) G()  {}
func (T) H()  {}
func (T) i()  {}

func (T) Write(b []byte) (int, error) { return 0, nil }

type U struct{}

func (U) E() {}

type V[X any] struct{}

func (V[X]) G() {}

func New() Inside { return T{} }

var _ Asserted = T{}

func seal(s sealed) {}
`,
		"p/p_windows.go": "package p\n\ntype W struct{}\n\nfunc (W) D() {}\n",
		"p/p_test.go":    "package p\n\ntype fake struct{}\n\nfunc (fake) C() {}\n",
		"q/q.go": `package q

import (
	"os"

	"example.com/threadtest/p"
)

var _ = os.Stdout

type Impl struct{}

type Far interface{ Z() }

func use(p.Elsewhere, p.Inside, p.Faked, p.Ported, p.Two, p.Standard, p.GenericImpl, p.Asserted, Far) {}
`,
		"r/r.go": "package r\n\ntype R struct{}\n\nfunc (R) Z() {}\n",
	})

	findings, err := eng.SoleImplementationsAcrossConfigs()
	if err != nil {
		t.Fatal(err)
	}

	var got []string
	for _, f := range findings {
		got = append(got, fmt.Sprintf("%s %s %v %v", f.Interface, f.Implementation, f.Consumers, f.Movable))
	}

	q := "example.com/threadtest/q"

	want := []string{
		fmt.Sprintf("Elsewhere *T [%s] true", q),
		fmt.Sprintf("Inside T [%s] false", q),
		fmt.Sprintf("Asserted T [%s] false", q),
		"sealed T [] false",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestSoleUsersAcrossConfigs(t *testing.T) {
	eng, _ := loadConfigsEngine(t, map[string]string{
		"p/p.go": `package p

type T struct{ n int }

var state int

func Free(a int) int { return Free(a - 1) }

func AsValue() int { return 0 }

func Both() {}

func Inside() {}

func caller() { Inside() }

func Constructor() *T { return nil }

func Private() { state++ }

func PrivateField() { _ = Shared().n }

func Shared() T { return T{} }

func UsesExported() { Both() }

func Ported() {}

func Mentioned() {}

func Taken() {}

func ForTests() {}

func Nowhere() {}

func (T) Method() {}
`,
		"p/p_test.go": "package p\n\nimport \"testing\"\n\nfunc TestFree(t *testing.T) { Free(1) }\n",
		"q/q.go": `package q

import "example.com/threadtest/p"

func Taken() {
	p.Free(1)
	_ = p.AsValue
	p.Both()
	p.Inside()
	p.Constructor().Method()
	p.Private()
	p.PrivateField()
	p.UsesExported()
	p.Ported()
	p.Mentioned()
	p.Taken()
}
`,
		"q/q_test.go":    "package q\n\nimport \"example.com/threadtest/p\"\n\nfunc helper() { p.ForTests() }\n",
		"r/r.go":         "package r\n\nimport \"example.com/threadtest/p\"\n\nfunc use() { p.Both() }\n",
		"r/r_windows.go": "package r\n\nimport \"example.com/threadtest/p\"\n\nfunc win() { p.Ported() }\n",
		"r/ignored.go":   "//go:build ignore\n\npackage main\n\nimport \"example.com/threadtest/p\"\n\nfunc main() { p.Mentioned() }\n",
	})

	findings, err := eng.SoleUsersAcrossConfigs()
	if err != nil {
		t.Fatal(err)
	}

	var got []string
	for _, f := range findings {
		got = append(got, fmt.Sprintf("%s:%d %s %s tests=%v taken=%v", filepath.Base(f.File), f.Line, f.Function, filepath.Base(f.User), f.OnlyTests, f.NameTaken))
	}

	want := []string{
		"p.go:7 Free q tests=false taken=false",
		"p.go:9 AsValue q tests=false taken=false",
		"p.go:25 UsesExported q tests=false taken=false",
		"p.go:31 Taken q tests=false taken=true",
		"p.go:33 ForTests q tests=true taken=false",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}
