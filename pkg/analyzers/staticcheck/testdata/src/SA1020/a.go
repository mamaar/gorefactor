package a

import (
	"net"
	"net/http"
)

func f(s string, h http.Handler) {
	net.Listen("tcp", "localhost")               // want `invalid port or service name in host:port pair`
	net.Listen("tcp4", "localhost:-1")           // want `invalid port or service name in host:port pair`
	http.ListenAndServe("8080", h)               // want `invalid port or service name in host:port pair`
	http.ListenAndServeTLS("x:99999", "", "", h) // want `invalid port or service name in host:port pair`
	net.Listen("tcp", ":8080")
	net.Listen("tcp", "[::1]:http")
	net.Listen("tcp", "")
	net.Listen("tcp", s)
	net.Listen("unix", "/tmp/sock")
	http.ListenAndServe("", h)
}
