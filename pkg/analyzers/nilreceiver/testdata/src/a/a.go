package a

type T struct{ n int }

func (t *T) Get() int {
	if t == nil { // want `method T.Get compares its receiver to nil`
		return 0
	}
	return t.n
}

func (t *T) Set(p *T) {
	if p == nil {
		return
	}
	t.n = p.n
}
