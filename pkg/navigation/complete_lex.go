package navigation

import (
	"bytes"
	"go/scanner"
	"go/token"
	"strings"
)

type opened struct {
	kind    token.Token
	ifs     bool // the brace of an if's block
	clauses bool // the brace of a switch or select

	after  token.Token // what comes before it
	commas int         // directly inside it, so far
}

// lexAt reads the tokens of content up to offset.
func lexAt(content []byte, offset int) lexed {
	var (
		s        scanner.Scanner
		out      lexed
		stack    []opened
		importAt int // depth of the brackets of the import declaration, or -1
		closedIf bool
		ifs      bool // an if or else has its block to come
		clauses  bool // as has a switch or select
	)

	importAt = -1
	start, _ := nameAround(content, offset)
	file := token.NewFileSet().AddFile("", -1, len(content))
	s.Init(file, content, nil, scanner.ScanComments)

	for {
		pos, tok, lit := s.Scan()
		at := file.Offset(pos)

		if tok == token.EOF || at >= offset {
			break
		}

		switch tok {
		case token.COMMENT:
			// A line comment goes to the end of its line, the other ends at */.
			end := at + len(lit)
			if offset < end || offset == end && (strings.HasPrefix(lit, "//") || !strings.HasSuffix(lit, "*/")) {
				out.quoted = true
				return out
			}

			continue
		case token.STRING, token.CHAR:
			closed := len(lit) > 1 && lit[len(lit)-1] == lit[0]
			end := at + len(lit)

			if offset < end || offset == end && !closed {
				out.quoted = true
				out.inImport = importAt >= 0 && tok == token.STRING
				out.from, out.to = at+1, end

				if closed {
					out.to--
				}

				return out
			}
		case token.INT, token.FLOAT, token.IMAG:
			if offset <= at+len(lit) {
				out.quoted = true
				return out
			}
		case token.IMPORT:
			importAt = len(stack)
		case token.FUNC, token.TYPE, token.VAR, token.CONST:
			importAt = -1
		case token.IF:
			ifs = true
		case token.SWITCH, token.SELECT:
			clauses = true
		case token.LPAREN, token.LBRACK, token.LBRACE:
			brace := tok == token.LBRACE
			stack = append(stack, opened{kind: tok, ifs: brace && ifs, clauses: brace && clauses})

			if brace {
				ifs, clauses = false, false
			}
		case token.RPAREN, token.RBRACK, token.RBRACE:
			closedIf = false

			if len(stack) > 0 {
				closedIf = tok == token.RBRACE && stack[len(stack)-1].ifs
				stack = stack[:len(stack)-1]
			}
		}

		// Semicolons the scanner adds are not of the text.
		if at < start && (tok != token.SEMICOLON || lit == ";") {
			out.previous = tok
			out.firstClause = tok == token.LBRACE && stack[len(stack)-1].clauses
			out.closedIf = tok == token.RBRACE && closedIf && !bytes.ContainsRune(content[at:start], '\n')
		}
	}

	lineFrom := bytes.LastIndexByte(content[:start], '\n') + 1
	out.topLevel = lineFrom == start && len(stack) == 0 && start < offset

	return out
}
