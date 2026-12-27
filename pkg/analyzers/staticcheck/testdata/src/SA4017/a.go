package a

import (
	"bytes"
	"strconv"
	"strings"
	"testing"
	"time"
)

func f(s string, b []byte, t time.Time, r *strings.Replacer) {
	strings.ToLower(s)                 // want `ToLower doesn't have side effects and its return value is ignored`
	strings.Replace(s, s, s, 1)        // want `Replace doesn't have side effects`
	bytes.TrimSpace(b)                 // want `TrimSpace doesn't have side effects`
	strconv.Itoa(1)                    // want `Itoa doesn't have side effects`
	t.Add(time.Second)                 // want `Add doesn't have side effects`
	r.Replace(s)                       // want `Replace doesn't have side effects`
	func() { strings.Repeat(s, -1) }() // want `Repeat doesn't have side effects`
	go strings.ToUpper(s)              // want `ToUpper doesn't have side effects`
	_ = strings.ToLower(s)
	var sb strings.Builder
	sb.WriteString(s)
	strings.Map(func(r rune) rune { println(); return r }, s)
}

func BenchmarkX(b *testing.B) {
	strings.ToLower("x")
	b.Run("x", func(b *testing.B) {
		strings.ToUpper("x")
	})
}

func helper(b *testing.B) {
	for b.Loop() {
		strings.ToLower("x")
	}
}
