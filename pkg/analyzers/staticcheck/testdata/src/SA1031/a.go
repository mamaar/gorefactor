package a

import (
	"encoding/ascii85"
	"encoding/base64"
	"encoding/hex"
)

func f(dst, src []byte) {
	hex.Encode(src, src)                      // want `overlapping dst and src`
	ascii85.Encode(src, src)                  // want `overlapping dst and src`
	base64.StdEncoding.Encode(dst[:], dst[:]) // want `overlapping dst and src`
	hex.Encode(dst, src)
	hex.Encode(dst[4:], dst[:4])
	hex.Decode(src, src)
}
