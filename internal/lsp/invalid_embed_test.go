package lsp

import "testing"

func TestServe_ATypeEmbeddingAnUndefinedOneIsNoError(t *testing.T) {
	r := serveRelated(t, map[string]string{
		"a.go": "package a\n\ntype S struct{ Undefined }\n\nfunc (S) M() {}\n",
	})

	if got := r.implementations(t, "a.go", "type |S "); len(got) != 0 {
		t.Errorf("implementations of S = %q", got)
	}
}
