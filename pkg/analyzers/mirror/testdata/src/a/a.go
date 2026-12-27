package a

import (
	"bufio"
	"bytes"
	"hash/maphash"
	"io"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"unicode/utf8"
)

type name string

type file struct{ *os.File }

func methods(s string, b []byte, r rune, sb *strings.Builder, bb bytes.Buffer, bw *bufio.Writer, f *os.File, rr *httptest.ResponseRecorder, mh *maphash.Hash, re *regexp.Regexp) {
	sb.Write([]byte(s))         // want `use \(\*strings.Builder\).WriteString`
	sb.WriteString(string(b))   // want `use \(\*strings.Builder\).Write$`
	sb.WriteString(string(r))   // want `use \(\*strings.Builder\).WriteRune`
	bb.Write([]byte("x"))       // want `use \(\*bytes.Buffer\).WriteString`
	bw.WriteString(string(b))   // want `use \(\*bufio.Writer\).Write$`
	defer f.Write([]byte(s))    // want `use \(\*os.File\).WriteString`
	rr.Write([]byte(s))         // want `use \(\*httptest.ResponseRecorder\).WriteString`
	mh.WriteString(string(b))   // want `use \(\*maphash.Hash\).Write$`
	re.Match([]byte(s))         // want `use \(\*regexp.Regexp\).MatchString`
	re.MatchString(string(b))   // want `use \(\*regexp.Regexp\).Match$`
	re.FindIndex([]byte(s))     // want `use \(\*regexp.Regexp\).FindStringIndex`
	re.FindAllStringIndex(string(b), 1) // want `use \(\*regexp.Regexp\).FindAllIndex`
}

func functions(s, t string, b, c []byte, r rune) {
	_ = bytes.Contains([]byte(s), []byte(t))        // want `use strings.Contains`
	_ = strings.HasPrefix(string(b), (string(c)))   // want `use bytes.HasPrefix`
	_ = bytes.IndexAny([]byte(s), "x")              // want `use strings.IndexAny`
	_ = strings.ContainsRune(string(b), r)          // want `use bytes.ContainsRune`
	_ = bytes.NewBuffer([]byte(s))                  // want `use bytes.NewBufferString`
	_ = bytes.NewBufferString(string(b))            // want `use bytes.NewBuffer$`
	_, _ = regexp.Match(s, []byte(t))               // want `use regexp.MatchString`
	_, _ = regexp.MatchString(s, string(b))         // want `use regexp.Match$`
	_, _ = utf8.DecodeRune([]byte(s))               // want `use utf8.DecodeRuneInString`
	_ = utf8.RuneCountInString(string(b))           // want `use utf8.RuneCount$`
	_ = maphash.Bytes(maphash.MakeSeed(), []byte(s)) // want `use maphash.String`
}

func fine(s, t string, b []byte, r rune, n name, sb *strings.Builder, w io.Writer, sw io.StringWriter, f file) {
	sb.Write(b)
	sb.WriteRune('x')
	sb.WriteString(s)
	w.Write([]byte(s))
	sw.WriteString(string(b))
	f.Write([]byte(s))
	sb.Write([]byte(n))
	sb.WriteString(string(n))
	_ = bytes.Contains([]byte(s), b)
	_ = bytes.Contains(b, []byte(t))
	_ = strings.Contains(string(b), t)
}
