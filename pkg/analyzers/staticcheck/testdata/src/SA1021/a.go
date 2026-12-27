package a

import (
	"bytes"
	"net"
)

func f(a, b net.IP, c []byte) {
	_ = bytes.Equal(a, b) // want `use net.IP.Equal to compare net.IPs`
	_ = bytes.Equal(a, c)
	_ = a.Equal(b)
}
