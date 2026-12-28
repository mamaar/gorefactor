package analysis

import (
	"bytes"
	"errors"
	"go/ast"
	"go/parser"
	"go/scanner"
	"go/token"
	"slices"
	"strings"
)

// maxRepairs bounds the parses spent on one broken file.
const maxRepairs = 12

// ParseRepaired is parser.ParseFile for code that is being written: where the
// text does not parse, the tree is that of a copy in which the unfinished parts
// are closed or blanked, so that what follows them is kept. What is kept has its
// offsets and lines in src. The error is the parser's own, of src.
//
// The tree is for looking code up only: it must not be rewritten or diagnosed.
func ParseRepaired(fset *token.FileSet, path string, src []byte, mode parser.Mode) (*ast.File, error) {
	file, own := parser.ParseFile(fset, path, src, mode|parser.AllErrors)
	if own == nil {
		return file, nil
	}

	fixed := repair(path, src)

	repaired, _ := parser.ParseFile(fset, path, fixed, mode|parser.AllErrors)

	// The parser recovers from some things better than blanking does.
	drop, keep := file, repaired
	if declarations(repaired) < declarations(file) {
		drop, keep = repaired, file
	} else if repaired != nil {
		fset.File(repaired.FileStart).SetLinesForContent(src)
	}

	// fset is to hold the file that is returned alone.
	if drop != nil {
		fset.RemoveFile(fset.File(drop.FileStart))
	}

	return keep, own
}

// declarations counts what file declares that the parser could read.
func declarations(file *ast.File) int {
	n := 0

	if file == nil {
		return -1
	}

	for _, decl := range file.Decls {
		_, bad := decl.(*ast.BadDecl)
		if !bad {
			n++
		}
	}

	return n
}

// repair returns src, of the same length, changed until it parses.
func repair(path string, src []byte) []byte {
	fixed := slices.Clone(src)
	failed := make(map[int]int) // repairs made in the declaration starting here

	for range maxRepairs {
		closeBrackets(fixed)

		_, err := parser.ParseFile(token.NewFileSet(), path, fixed, parser.SkipObjectResolution)

		list, ok := errors.AsType[scanner.ErrorList](err)
		if !ok || len(list) == 0 {
			break
		}

		at := min(list[0].Pos.Offset, len(fixed))
		from, to := declarationAt(fixed, at)
		failed[from]++

		// A declaration that stays broken goes altogether.
		if failed[from] > 3 || !blankAt(fixed, at) {
			blank(fixed, from, to)
		}
	}

	return fixed
}

// blankAt blanks what is likely unfinished at or before the error at at, and
// reports whether there was something to blank.
func blankAt(src []byte, at int) bool {
	before := bytes.TrimRight(src[:at], " \t\r\n")

	// A dot or an operator with nothing after it goes alone: what it follows
	// can still be looked up.
	if len(before) > 0 && strings.IndexByte(".+-*/&|=<>!,", before[len(before)-1]) >= 0 && !bytes.HasSuffix(before, []byte("*/")) {
		end := len(before)
		start := end - 1

		for start > 0 && strings.IndexByte("+-*/&|=<>!:^%", src[start-1]) >= 0 {
			start--
		}

		blank(src, start, end)

		return true
	}

	line := lineStart(src, at)

	// An error at the start of a line mostly comes of the line before.
	if len(bytes.TrimSpace(src[line:at])) == 0 && len(before) > 0 {
		line = lineStart(src, len(before)-1)
	}

	end := lineEnd(src, line)
	text := bytes.TrimSpace(src[line:end])

	if len(text) == 0 || len(bytes.Trim(text, "})]")) == 0 || bytes.HasPrefix(src[line:end], []byte("package ")) {
		return false
	}

	blank(src, line, end)

	return true
}

func blank(src []byte, from, to int) {
	for i := from; i < to; i++ {
		if src[i] != '\n' {
			src[i] = ' '
		}
	}
}

func lineStart(src []byte, at int) int { return bytes.LastIndexByte(src[:at], '\n') + 1 }

func lineEnd(src []byte, at int) int {
	i := bytes.IndexByte(src[at:], '\n')
	if i < 0 {
		return len(src)
	}

	return at + i
}

// startsDeclaration reports whether the line at at begins a declaration at
// package level, as gofmt writes one.
func startsDeclaration(src []byte, at int) bool {
	for _, keyword := range []string{"func", "type", "var", "const", "import"} {
		rest, ok := bytes.CutPrefix(src[at:], []byte(keyword))
		if ok && len(rest) > 0 && (rest[0] == ' ' || rest[0] == '(' && keyword != "func") {
			return true
		}
	}

	return false
}

// declarationAt returns the lines of the declaration around at.
func declarationAt(src []byte, at int) (from, to int) {
	for from = lineStart(src, at); from > 0 && !startsDeclaration(src, from); {
		from = lineStart(src, from-1)
	}

	for to = lineEnd(src, at); to < len(src) && !startsDeclaration(src, to+1); {
		to = lineEnd(src, to+1)
	}

	return from, to
}

type bracket struct {
	kind   token.Token
	at     int
	indent int
	line   int // offset of its line
}

var opens = map[token.Token]token.Token{token.RPAREN: token.LPAREN, token.RBRACK: token.LBRACK, token.RBRACE: token.LBRACE}

var closers = map[token.Token]byte{token.LPAREN: ')', token.LBRACK: ']', token.LBRACE: '}'}

// closeBrackets matches the brackets of each declaration, going by the
// indentation where they do not add up, and closes or blanks those left over.
// Literals and comments left open are blanked too: they hide all that follows.
func closeBrackets(src []byte) {
	var (
		s     scanner.Scanner
		stack []bracket
		last  int // end of the last token
	)

	fset := token.NewFileSet()
	file := fset.AddFile("", fset.Base(), len(src))
	s.Init(file, src, nil, scanner.ScanComments)

	// finish closes what is open before limit, the end of its declaration.
	finish := func(limit int) {
		for _, open := range slices.Backward(stack) {
			from := last

			if open.kind != token.LBRACE {
				from = lineEnd(src, open.at)
			}

			if !insert(src, from, limit, closers[open.kind]) {
				blank(src, open.line, lineEnd(src, open.line))
			}
		}

		stack = stack[:0]
	}

	for {
		pos, tok, lit := s.Scan()
		if tok == token.EOF {
			break
		}

		at := file.Offset(pos)

		switch {
		case tok == token.STRING && lit[0] == '`' && (len(lit) == 1 || lit[len(lit)-1] != '`'),
			tok == token.COMMENT && strings.HasPrefix(lit, "/*") && !strings.HasSuffix(lit, "*/"):
			blank(src, at, lineEnd(src, at))
			closeBrackets(src)

			return
		case tok == token.COMMENT:
			continue
		}

		line := lineStart(src, at)

		if at == line && tok.IsKeyword() && startsDeclaration(src, at) {
			finish(at)
		}

		indent := len(src[line:at]) - len(bytes.TrimLeft(src[line:at], " \t"))

		switch tok {
		case token.LPAREN, token.LBRACK, token.LBRACE:
			stack = append(stack, bracket{tok, at, indent, line})
		case token.RPAREN, token.RBRACK, token.RBRACE:
			i := matching(stack, opens[tok], line, indent)
			if i < 0 {
				blank(src, at, at+1)
				continue
			}

			// What was opened inside and not closed is left unfinished.
			for _, open := range slices.Backward(stack[i+1:]) {
				// A block ends before what closes the one around it, the rest
				// with their line.
				from := last

				if open.kind != token.LBRACE {
					from = lineEnd(src, open.at)
				}

				if !insert(src, from, at, closers[open.kind]) {
					blank(src, open.line, lineEnd(src, open.line))
				}
			}

			stack = stack[:i]
		}

		if tok != token.SEMICOLON {
			width := len(lit)

			if width == 0 {
				width = len(tok.String())
			}

			last = min(at+width, len(src))
		}
	}

	finish(len(src))
}

// matching returns the opener that a closer of kind, on the line at line with
// indent, closes, or -1.
func matching(stack []bracket, kind token.Token, line, indent int) int {
	innermost := -1

	for i, open := range slices.Backward(stack) {
		if open.kind != kind {
			continue
		}

		if open.line == line || open.indent == indent {
			return i
		}

		if innermost < 0 {
			innermost = i
		}
	}

	return innermost
}

// insert writes closer over white space between from and limit, keeping a line
// break after it where code follows. It reports whether there was room.
func insert(src []byte, from, limit int, closer byte) bool {
	isSpace := func(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }

	// A line comment would swallow it.
	end := lineEnd(src, from)
	if bytes.Contains(src[from:end], []byte("//")) {
		from = end
	}

	for i := from; i < limit; i++ {
		if !isSpace(src[i]) {
			continue
		}

		switch {
		case limit == len(src), i+1 == limit && strings.IndexByte(")]}", src[limit]) >= 0:
			src[i] = closer
		case i+1 < limit && isSpace(src[i+1]):
			src[i], src[i+1] = closer, '\n'
		default:
			continue
		}

		return true
	}

	return false
}
