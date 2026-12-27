package a

import (
	"math/rand"
	v2 "math/rand/v2"
)

func f(r *rand.Rand, r2 *v2.Rand, n int) {
	_ = rand.Intn(1)   // want `is always zero`
	_ = rand.Int31n(1) // want `is always zero`
	_ = rand.Int63n(1) // want `is always zero`
	_ = r.Intn(1)      // want `is always zero`
	_ = v2.IntN(1)     // want `is always zero`
	_ = v2.Int32N(1)   // want `is always zero`
	_ = v2.Int64N(1)   // want `is always zero`
	_ = v2.UintN(1)    // want `is always zero`
	_ = v2.Uint32N(1)  // want `is always zero`
	_ = v2.Uint64N(1)  // want `is always zero`
	_ = v2.N(1)        // want `is always zero`
	_ = r2.IntN(1)     // want `is always zero`
	_ = rand.Intn(2)
	_ = rand.Intn(n)
}
