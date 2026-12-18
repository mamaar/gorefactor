package a

import "strings"

type T struct {
	name string
	t    int
}

func (t *T) One() string { return t.name }

func (t T) Two() string { return t.name }

func (x *T) Three(n int) string { // want `receiver x of T.Three should be t, as in the other methods of T`
	f := func() string { return x.name }

	return x.name + f() + strings.Repeat(x.One(), n+x.t)
}

func (x *T) TypeSwitch(v any) any { // want `receiver x of T.TypeSwitch should be t`
	switch t := v.(type) {
	case int:
		return t
	}

	return x
}

func (self *T) Taken(t int) int { // want `receiver self of T.Taken should be t`
	return self.t + t
}

func (_ *T) Blank() {}

func (*T) Unnamed() {}

func (x *T) Kept() {} //nolint:receivername // deliberate

type Tie struct{}

func (a Tie) First() {}

func (b Tie) Second() {} // want `receiver b of Tie.Second should be a`

type Box[K comparable, V any] struct{ m map[K]V }

func (b *Box[K, V]) Get(k K) V { return b.m[k] }

func (b *Box[_, _]) Len() int { return len(b.m) }

func (box *Box[K, V]) Set(k K, v V) { box.m[k] = v } // want `receiver box of Box.Set should be b`

type Shadow struct{}

func (strings Shadow) One() {}

func (strings Shadow) Two() {}

func (s Shadow) Three() string { return strings.ToUpper("x") } // want `receiver s of Shadow.Three should be strings`

type InTests struct{}

func (i InTests) One() {}
