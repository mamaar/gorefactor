package a

import (
	"io"
	"os"
)

func f(s io.Seeker, file *os.File, n int64) {
	s.Seek(io.SeekStart, 0)  // want `the first argument of io.Seeker is the offset`
	file.Seek(io.SeekEnd, 0) // want `the first argument of io.Seeker is the offset`
	s.Seek(0, io.SeekStart)
	s.Seek(n, io.SeekCurrent)
	s.Seek(0, 0)
}
