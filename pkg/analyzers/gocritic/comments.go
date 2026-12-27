package gocritic

import (
	"go/ast"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	// pragma matches //word:, such as //go: and //TODO:.
	pragma = regexp.MustCompile(`^//[\w-]+:`)

	generatedBy = regexp.MustCompile(`(?i)this (file|code) (is|was) (automatically )?generated`)

	deprecation = regexp.MustCompile(`(?i)^(this (function|type) is deprecated|deprecated[.!]? use \S|deprecated in \S|\[\[deprecated\]\]|note: deprecated)`)
)

// misspellings are the ways "deprecated" is often typed wrong.
const misspellings = "dprecated derecated depecated deprcated deprecatd deprected deprecaed depreacted deprecate derpecated"

func (c checker) comments(file *ast.File) {
	for _, group := range file.Comments {
		// One report for a group, such as commented out code, is enough.
		for _, comment := range group.List {
			if unspaced(comment.Text) {
				c.report(comment.Pos(), "commentFormatting", "put a space between `//` and comment text")
				break
			}
		}
	}

	if file.Doc != nil && generatedBy.MatchString(file.Doc.Text()) {
		c.report(file.Doc.Pos(), "codegenComment", "comment should match `Code generated .* DO NOT EDIT.` regexp")
	}

	for _, decl := range file.Decls {
		ast.Inspect(decl, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.FuncDecl:
				c.deprecated(n.Doc)
			case *ast.GenDecl:
				c.deprecated(n.Doc)
			case *ast.TypeSpec:
				c.deprecated(n.Doc)
			case *ast.ValueSpec:
				c.deprecated(n.Doc)
			case *ast.Field:
				c.deprecated(n.Doc)
			}

			return true
		})
	}
}

// unspaced reports whether comment is prose that starts right after //.
// Directives, markers and comments of one character are not.
func unspaced(comment string) bool {
	text, ok := strings.CutPrefix(comment, "//")
	if !ok || len(text) < 2 {
		return false
	}

	first, _ := utf8.DecodeRuneInString(text)
	if unicode.IsSpace(first) || strings.ContainsRune("-#!+=/", first) || pragma.MatchString(comment) {
		return false
	}

	prefixes := []string{"nolint", "region", "endregion", "<editor-fold", "</editor-fold", "noinspection ", "export "}

	return !slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(text, p) })
}

// deprecated reports the first line of doc that means to deprecate and does not
// say so as tools expect.
func (c checker) deprecated(doc *ast.CommentGroup) {
	if doc == nil {
		return
	}

	before := ""

	for _, comment := range doc.List {
		line, ok := strings.CutPrefix(comment.Text, "// ")
		if ok {
			c.deprecationLine(comment, line, before)
		}

		before = strings.TrimSpace(strings.TrimPrefix(comment.Text, "//"))
	}
}

func (c checker) deprecationLine(comment *ast.Comment, line, before string) {
	const want = "Deprecated: "

	report := func(format string, args ...any) {
		c.report(comment.Pos(), "deprecatedComment", format, args...)
	}
	word, _, colon := strings.Cut(line, ": ")

	switch {
	case strings.HasPrefix(line, want):
		if before != "" {
			report("`Deprecated: ` notices should be in a dedicated paragraph, separated from the rest")
		}
	case strings.HasPrefix(line, "Deprecated, "):
		report("use `:` instead of `,` in `Deprecated, `")
	case colon && strings.EqualFold(word, "deprecated"):
		report("use `Deprecated: ` (note the casing) instead of `%s: `", word)
	case colon && oneOf(strings.ToLower(word), misspellings):
		report("typo in `%s`; should be `Deprecated`", word)
	case deprecation.MatchString(line):
		report("the proper format is `Deprecated: <text>`")
	}
}
