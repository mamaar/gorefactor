//go:build ignore
// +build ignore

package a

// This is a comment // want `commentFormatting: put a space between`
var one int

// then // want `commentFormatting`
var two int

// nolint
// TODO: x
// -dash
// #region
// !bang
// =eq
//
//	tab
//
// /triple
// region name
// endregion
// <editor-fold>
// noinspection x
// http://example.com
// x
//
//go:generate x
//export Foo
var three int

// one group // want `commentFormatting`
// is reported once
var five int

/*block*/
var four int

// deprecated: use x // want `deprecatedComment: use .Deprecated: . \(note the casing\) instead of .deprecated: .`
func casing() {}

// Some text.
// Deprecated: use x // want `deprecatedComment: .Deprecated: . notices should be in a dedicated paragraph`
func paragraph() {}

// Some text.
//
// Deprecated: use x
func fine() {}

// Deprecated, use x // want `deprecatedComment: use .:. instead of .,.`
func comma() {}

// Dprecated: use x // want `deprecatedComment: typo in .Dprecated.; should be .Deprecated.`
func typo() {}

// Deprecated! use x // want `deprecatedComment: the proper format is .Deprecated: <text>.`
func bang() {}

// Deprecated in Go 1.1. // want `deprecatedComment: the proper format`
func since() {}

// NOTE: Deprecated. // want `deprecatedComment`
func note() {}

// This type is deprecated. // want `deprecatedComment`
type old struct {
	// deprecated: field // want `deprecatedComment`
	f int
	g int // deprecated: trailing
}

// This is DEPRECATED.
func shouting() {
	// deprecated: inside
}

// Deprecated. x
func dotted() {}
