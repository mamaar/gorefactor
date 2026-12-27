package a

import "strconv"

func f(s string, n int) {
	strconv.ParseComplex(s, 32)             // want `'bitSize' argument is invalid, must be either 64 or 128`
	strconv.ParseFloat(s, 10)               // want `'bitSize' argument is invalid, must be either 32 or 64`
	strconv.ParseInt(s, 1, 64)              // want `'base' must not be smaller than 2`
	strconv.ParseInt(s, 37, 64)             // want `'base' must not be larger than 36`
	strconv.ParseInt(s, 10, 65)             // want `'bitSize' argument is invalid, must be within 0 and 64`
	strconv.ParseUint(s, -1, 64)            // want `'base' must not be smaller than 2`
	strconv.FormatComplex(0, 'y', -1, 128)  // want `'fmt' argument is invalid`
	strconv.FormatFloat(0, 'f', -1, 16)     // want `'bitSize' argument is invalid`
	strconv.FormatInt(0, 0)                 // want `'base' must not be smaller than 2`
	strconv.FormatUint(0, 40)               // want `'base' must not be larger than 36`
	strconv.AppendFloat(nil, 0, 'z', 1, 64) // want `'fmt' argument is invalid`
	strconv.AppendInt(nil, 0, 1)            // want `'base' must not be smaller than 2`
	strconv.AppendUint(nil, 0, 1)           // want `'base' must not be smaller than 2`
	strconv.ParseInt(s, 0, 0)
	strconv.ParseInt(s, 36, 64)
	strconv.ParseFloat(s, 32)
	strconv.FormatFloat(0, 'g', -1, 64)
	strconv.FormatInt(0, n)
}
