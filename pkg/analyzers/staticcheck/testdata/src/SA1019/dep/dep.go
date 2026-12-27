package dep

// Deprecated: use New.
func OldFunc() {}

// OldVar is old.
//
// Deprecated: no.
var OldVar = 1

// Deprecated: no.
const OldConst = 1

// Deprecated: no.
type OldType int

type T struct {
	// Deprecated: no.
	OldField int
}

// Deprecated: no.
func (T) OldMethod() {}

type I interface {
	// Deprecated: no.
	OldIMethod()
}

type G[E any] struct{}

// Deprecated: no.
func (G[E]) Old() {}

// Deprecated: group.
var (
	Group = 1
)

var (
	Trailing = 1 // Deprecated: trailing.
)

// Middle does.
// Deprecated: not a paragraph of its own.
var Middle = 1

func inside() { OldFunc() }
