package a

import (
	"bytes"
	"strings"
)

const prefix = "ab"

func f(s, p string, b, bp []byte) {
	if strings.HasPrefix(s, p) { // want `should replace this if statement with an unconditional strings.TrimPrefix`
		s = s[len(p):]
	}

	if strings.HasSuffix(s, p) { // want `unconditional strings.TrimSuffix`
		s = s[:len(s)-len(p)]
	}

	if strings.HasPrefix(s, prefix) { // want `strings.TrimPrefix`
		s = s[2:]
	}

	if strings.HasSuffix(s, "ab") { // want `strings.TrimSuffix`
		s = s[:len(s)-2]
	}

	if bytes.HasPrefix(b, bp) { // want `bytes.TrimPrefix`
		b = b[len(bp):]
	}

	if strings.HasPrefix(s, "&") { // want `strings.TrimPrefix`
		s = strings.TrimPrefix(s, "&")
	}

	if strings.Contains(s, "&") { // want `unconditional strings.Replace`
		s = strings.Replace(s, "&", "", -1)
	}

	if strings.Contains(s, "&") {
		s = strings.ReplaceAll(s, "&", "")
	}

	if strings.Contains(s, "&") {
		s = strings.Replace(s, "x", "", -1)
	}

	if strings.Contains(s, "&") {
		s = strings.TrimPrefix(s, "&")
	}

	if strings.HasPrefix(s, "ab") {
		s = s[3:]
	}

	if strings.HasPrefix(s, p) {
		s = s[len(p):]
	} else {
		println()
	}

	t := s
	if strings.HasPrefix(s, p) {
		t = s[len(p):]
	}

	_, _ = t, b
}
