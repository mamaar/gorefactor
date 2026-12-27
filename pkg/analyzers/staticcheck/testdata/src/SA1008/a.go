package a

import (
	"net/http"
	"net/textproto"
)

const etag = "etag"

type header = http.Header

func f(h http.Header, r *http.Request, m textproto.MIMEHeader, plain map[string][]string, k string) {
	_ = h["etag"]                    // want `keys in http.Header are canonicalized`
	_ = r.Header["content-type"]     // want `keys in http.Header are canonicalized`
	_, _ = h[etag]                   // want `keys in http.Header are canonicalized`
	for range h["x-Forwarded-For"] { // want `keys in http.Header are canonicalized`
	}
	_ = len(h["WWW-Authenticate"]) // want `keys in http.Header are canonicalized`
	h["etag"] = nil
	_ = h["Etag"]
	_ = h["not a token"]
	_ = h[k]
	_ = plain["etag"]
	_ = m["etag"]
}

func appends(h http.Header) {
	h["etag"] = append(h["etag"], "x")
	h["etag"] = h["dnt"] // want `"dnt" is not canonical`
}
