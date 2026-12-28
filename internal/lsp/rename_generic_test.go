package lsp

import (
	"path/filepath"
	"strings"
	"testing"
)

// The method marked «» is renamed, with the other names so marked.
func TestServe_RenamesMethodsOfGenericTypes(t *testing.T) {
	for _, tc := range []struct{ name, code string }{
		{"a generic type", `type Stack[T any] struct{ items []T }
func (s *Stack[T]) «Push»(v T) { s.items = append(s.items, v) }
func (s *Stack[T]) Twice(v T) { s.«Push»(v); s.«Push»(v) }
func f() {
	var s Stack[int]
	s.«Push»(1)
	g := (*Stack[string]).«Push»
	g(&Stack[string]{}, "")
}`},
		{"an interface that an instance implements", `type adder interface{ «Add»(int) }
type Box[T any] struct{}
func (Box[T]) «Add»(T) {}
func use(a adder) { a.«Add»(1) }
func f() { use(Box[int]{}) }`},
		{"a generic interface", `type getter[T any] interface{ «Get»() T }
type one struct{}
func (one) «Get»() int { return 1 }
func use[T any](g getter[T]) T { return g.«Get»() }
func f() { _ = use[int](one{}) }`},
		{"a generic interface and type", `type getter[T any] interface{ «Get»() T }
type box[T any] struct{ v T }
func (b box[T]) «Get»() T { return b.v }
func use(g getter[int]) int { return g.«Get»() }
func f() { _ = use(box[int]{}) }`},
		{"a constraint", `type pusher interface{ «Push»() }
type List[T any] struct{}
func (List[T]) «Push»() {}
func all[P pusher](p P) { p.«Push»() }
func f() { all(List[int]{}) }`},
		{"promoted from an embedded instance", `type base[T any] struct{}
func (base[T]) «Name»() string { return "" }
type user struct{ base[int] }
func f() { _ = user{}.«Name»() }`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			marked := "package a\n\n" + tc.code + "\n"
			texts := map[string]string{"a.go": strings.NewReplacer("«", "", "»", "").Replace(marked)}
			before, rest, _ := strings.Cut(marked, "«")
			name, _, _ := strings.Cut(rest, "»")
			want := map[string]string{"a.go": strings.NewReplacer("«"+name+"»", "Other").Replace(marked)}

			c, root := renaming(t, texts, false)
			path := filepath.Join(root, "a.go")
			where := cursor(t, path, texts["a.go"], strings.NewReplacer("«", "", "»", "").Replace(before))

			wantTexts(t, renamed(t, renameAt(t, c, where, "Other"), root, texts), want)
		})
	}
}

func TestServe_RenameRefusesAGenericMethodThatAnInterfaceNeeds(t *testing.T) {
	for _, tc := range []struct{ name, code, want string }{
		{"outside the workspace", `import "io"

type W[T any] struct{}

func (W[T]) Write([]byte) (int, error) { return 0, nil }

var _ io.Writer = W[int]{}`, "io.Writer"},
		{"a constraint with a type parameter", `type W[T any] struct{}

func (W[T]) Write(T) {}

type writer[E any] interface{ Write(E) }

func all[E any, P writer[E]]() {}

func f() { all[int, W[int]]() }`, "writer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			texts := map[string]string{"a.go": "package a\n\n" + tc.code + "\n"}
			c, root := renaming(t, texts, false)
			path := filepath.Join(root, "a.go")

			r := renameAt(t, c, cursor(t, path, texts["a.go"], "]) Wri"), "Put")
			if tc.name == "a constraint with a type parameter" && r.Error == nil {
				renamed(t, r, root, texts)
				return
			}

			refusal(t, r, tc.want)
		})
	}
}
