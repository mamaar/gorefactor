package a

import "time"

type t int

type s string

const (
	a t = 1 // want `only the first constant in this group has an explicit type`
	b   = 2
)

const (
	c t = iota
	d
)

const (
	e t = 1
	f t = 2
)

const (
	g t = 1
	h   = "x"
)

const (
	i time.Duration = 1
	j               = time.Second
)

const (
	k s = "a" // want `only the first constant`
	l   = "b"
)

const (
	m t = 1

	n = 2
)

const (
	o = 1
	p = 2
)

const (
	q t = 1
)

const (
	r, u t = 1, 2
	v      = 3
)

const (
	s1 t = -1 // want `only the first constant in this group has an explicit type`
	s2   = 0
)

const (
	u1 uint16 = 0x7
	// The masks.
	u2 = 0x01
	u3 = 0x18
)
