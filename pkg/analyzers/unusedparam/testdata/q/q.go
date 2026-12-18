package q

import (
	"io"

	"example.com/unusedparam/p"
)

var _ io.Writer = p.T{}

func use(h p.Handler) int {
	h.Handle(1)

	return p.Same(1, true) + p.Same(2, true) + p.Unread(1, 2)
}
