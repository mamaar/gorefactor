package a

import (
	"encoding/binary"
	"io"
)

type good struct {
	A uint16
	B [4]int32
	_ [2]byte
}

type bad struct {
	A uint16
	B int
}

func f(w io.Writer, r io.Reader, v any, n int) {
	binary.Write(w, binary.LittleEndian, n)                 // want `cannot be used with binary.Write`
	binary.Write(w, binary.LittleEndian, "x")               // want `cannot be used with binary.Write`
	binary.Write(w, binary.LittleEndian, bad{})             // want `cannot be used with binary.Write`
	binary.Write(w, binary.LittleEndian, []int{1})          // want `cannot be used with binary.Write`
	binary.Write(w, binary.LittleEndian, map[int32]int32{}) // want `cannot be used with binary.Write`
	binary.Write(w, binary.LittleEndian, good{})
	binary.Write(w, binary.LittleEndian, &good{})
	binary.Write(w, binary.LittleEndian, []uint32{1})
	binary.Write(w, binary.LittleEndian, true)
	binary.Write(w, binary.LittleEndian, v)
}

func g[T int32 | int64](w io.Writer, x T) {
	binary.Write(w, binary.LittleEndian, x)
}
