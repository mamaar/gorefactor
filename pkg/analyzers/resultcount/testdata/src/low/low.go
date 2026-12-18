package low

func one() int { return 0 }

func two() (int, error) { return 0, nil } // want `two has 2 results, more than 1`
