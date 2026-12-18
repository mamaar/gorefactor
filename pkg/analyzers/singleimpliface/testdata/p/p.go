package p

type Store interface { // want `interface Store has one implementation, \*Mem, declared beside it: move it to its consumer with move_symbol {"symbol":"Store","from_package":"example.com/singleimpliface/p","to_package":"example.com/singleimpliface/q"}`
	Load() int
}

type Mem struct{}

func (*Mem) Load() int { return 0 }

type Cache interface{ Get() int } // want `interface Cache has one implementation, Map, declared beside it: use Map, or declare the interface where it is consumed`

type Map struct{}

func (Map) Get() int { return 0 }

func New() Cache { return Map{} }

type Kept interface{ Get() int } //nolint:singleimpliface // a seam

func NewKept() Kept { return Map{} }

type Two interface{ Do() }

type One struct{}

func (One) Do() {}

type Other struct{}

func (Other) Do() {}

func NewTwo() Two { return One{} }
