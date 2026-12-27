package a

type w struct{ buf []byte }

func (w) Write(p []byte) (int, error) {
	p[0] = 1            // want `io.Writer.Write must not modify the provided buffer`
	p[1]++              // want `io.Writer.Write must not modify the provided buffer`
	p[len(p)-1] += 2    // want `io.Writer.Write must not modify the provided buffer`
	_ = append(p, '\n') // want `io.Writer.Write must not modify the provided buffer`
	return len(p), nil
}

type copies struct{ buf []byte }

func (c *copies) Write(p []byte) (n int, err error) {
	c.buf = append(c.buf, p...)
	p = append([]byte(nil), p...)
	p[0] = 1

	return len(p), nil
}

type other struct{}

func (other) Write(p []byte) int {
	p[0] = 1

	return 0
}

func (other) Scrub(p []byte) (int, error) {
	p[0] = 1

	return 0, nil
}
