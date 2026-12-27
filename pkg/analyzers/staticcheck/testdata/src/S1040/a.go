package a

type e interface{ error }

func f(x any, err error, y e) {
	_ = x.(any)        // want `type assertion to the same type: x already has type any`
	_, _ = err.(error) // want `err already has type error`
	_ = y.(e)          // want `y already has type e`
	_ = y.(error)
	_ = x.(int)

	switch x.(type) {
	}
}
