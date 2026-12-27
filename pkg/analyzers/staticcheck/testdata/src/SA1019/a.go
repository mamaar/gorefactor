package a

import (
	"SA1019/dep"
	. "SA1019/dep"
	"SA1019/gone" // want `SA1019/gone is deprecated: gone.`
	"io/ioutil"   // want `io/ioutil is deprecated`
)

var _ = gone.X

var _ = ioutil.Discard // want `io/ioutil.Discard is deprecated`

func use(d dep.T, i dep.I, g dep.G[int]) {
	dep.OldFunc()          // want `SA1019/dep.OldFunc is deprecated: use New.`
	_ = dep.OldVar         // want `dep.OldVar is deprecated`
	_ = dep.OldConst       // want `dep.OldConst is deprecated`
	var _ dep.OldType      // want `dep.OldType is deprecated`
	_ = d.OldField         // want `\(SA1019/dep.T\).OldField is deprecated`
	d.OldMethod()          // want `\(SA1019/dep.T\).OldMethod is deprecated`
	i.OldIMethod()         // want `OldIMethod is deprecated`
	g.Old()                // want `Old is deprecated`
	_ = dep.T{OldField: 1} // want `OldField is deprecated`
	_ = dep.Group          // want `dep.Group is deprecated: group.`
	_ = dep.Trailing
	_ = dep.Middle
	OldFunc()
}

// A deprecated type may be made of another.
//
// Deprecated: x.
type alias = dep.OldType // want `dep.OldType is deprecated` alias:"Deprecated: x."

// Deprecated: x.
func old() { // want old:"Deprecated: x."
	dep.OldFunc()
}
