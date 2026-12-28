package lsp

import (
	"bytes"
	"fmt"
	"net/url"
	"slices"
	"unicode/utf8"

	"github.com/mamaar/gorefactor/pkg/navigation"
)

type position struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}

type span struct {
	Start position `json:"start"`
	End   position `json:"end"`
}

type location struct {
	URI   string `json:"uri"`
	Range span   `json:"range"`
}

// encoding is the unit a position's character counts.
type encoding string

const (
	utf8Encoding  encoding = "utf-8"
	utf16Encoding encoding = "utf-16"
)

// offset returns the byte offset of p in content, at the end of the line if p
// is past it.
func (e encoding) offset(content []byte, p position) (int, error) {
	start := 0

	for range p.Line {
		i := bytes.IndexByte(content[start:], '\n')
		if i < 0 {
			return 0, fmt.Errorf("line %d is past the end of the file", p.Line+1)
		}

		start += i + 1
	}

	line := content[start:]

	end := bytes.IndexByte(line, '\n')
	if end >= 0 {
		line = line[:end]
	}

	at := 0
	for units := 0; at < len(line) && units < p.Character; {
		size, width := e.step(line[at:])
		at += size
		units += width
	}

	return start + at, nil
}

// position returns the place of the byte at offset in content.
func (e encoding) position(content []byte, offset int) position {
	before := content[:offset]
	p := position{Line: bytes.Count(before, []byte{'\n'})}

	line := before[bytes.LastIndexByte(before, '\n')+1:]
	for len(line) > 0 {
		size, width := e.step(line)
		line = line[size:]
		p.Character += width
	}

	return p
}

// step returns the bytes the first character of text takes and what it counts as.
func (e encoding) step(text []byte) (size, width int) {
	if e == utf8Encoding {
		return 1, 1
	}

	r, size := utf8.DecodeRune(text)
	if r > 0xFFFF {
		return size, 2
	}

	return size, 1
}

// span is the range of l in content, the text of its file.
func (s *server) span(content []byte, l navigation.Location) span {
	return span{Start: s.encoding.position(content, l.Offset), End: s.encoding.position(content, l.End)}
}

// locations converts ranges of bytes to the client's terms, reading each file once.
func (s *server) locations(snap *navigation.Snapshot, ranges []navigation.Location) ([]location, error) {
	contents := make(map[string][]byte)
	out := make([]location, 0, len(ranges))

	for _, r := range ranges {
		content, ok := contents[r.Path]
		if !ok {
			var err error

			content, err = snap.ReadFile(r.Path)
			if err != nil {
				return nil, fmt.Errorf("read a result: %w", err)
			}

			contents[r.Path] = content
		}

		if r.End > len(content) {
			return nil, fmt.Errorf("%s changed on disk without notice", r.Path)
		}

		out = append(out, location{URI: uriOf(r.Path), Range: s.span(content, r)})
	}

	return out, nil
}

func uriOf(path string) string {
	return (&url.URL{Scheme: "file", Path: path}).String()
}

func pathOf(uri string) (string, error) {
	u, err := url.Parse(uri)
	if err != nil {
		return "", fmt.Errorf("uri: %w", err)
	}

	if u.Scheme != "file" || u.Path == "" {
		return "", fmt.Errorf("not a file uri: %s", uri)
	}

	return u.Path, nil
}

// lineIndex places many offsets of one text without reading it for each.
type lineIndex struct {
	encoding encoding
	content  []byte
	starts   []int // the offset of each line
}

func (e encoding) index(content []byte) lineIndex {
	starts := []int{0}

	for i, c := range content {
		if c == '\n' {
			starts = append(starts, i+1)
		}
	}

	return lineIndex{encoding: e, content: content, starts: starts}
}

func (l lineIndex) position(offset int) position {
	line, found := slices.BinarySearch(l.starts, offset)
	if !found {
		line--
	}

	return position{Line: line, Character: l.width(l.content[l.starts[line]:offset])}
}

// width is what text counts as.
func (l lineIndex) width(text []byte) int {
	n := 0

	for len(text) > 0 {
		size, width := l.encoding.step(text)
		text = text[size:]
		n += width
	}

	return n
}

func (l lineIndex) span(from, to int) span {
	return span{Start: l.position(from), End: l.position(to)}
}
