package a

func three() (int, string, error) { return 0, "", nil }

func four() (a, b int, c string, err error) { return } // want `four has 4 results, more than 3: return a struct`

func kept() (a, b, c, d int) { return } //nolint:resultcount // a tuple

type T struct{}

func (*T) Many() (a, b, c, d int) { return } // want `T.Many has 4 results`

type Getter interface {
	All() (a, b, c, d int) // want `Getter.All has 4 results`
}

func (*T) All() (a, b, c, d int) { return }
