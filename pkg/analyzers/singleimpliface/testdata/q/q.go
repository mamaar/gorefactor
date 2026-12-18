package q

import "example.com/singleimpliface/p"

func use(s p.Store) int { return s.Load() }
