package tested

import "testing"

func TestX(t *testing.T) { onlyTest() }

func helper(t *testing.T) {} // want `func helper is unused`

// A test assigns to a variable to keep the compiler from dropping the work.
var sink int

func init() { sink = 1 }
