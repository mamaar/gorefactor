package lsp

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestServe_WhatAssemblyUsesKeepsItsNameSignatureAndPackage(t *testing.T) {
	module := func(decls string) map[string]string {
		return map[string]string{
			"go.mod":        "module example.com/a\n\ngo 1.24\n",
			"p/p.go":        "package p\n\n" + decls,
			"p/p_amd64.s":   "TEXT ·Y(SB), 0, $0-0\n\tCALL ·gone(SB)\n\tMOVQ ·word(SB), AX\n\tRET\n",
			"p/p_arm64.s":   "TEXT ·Y(SB), 0, $0-0\n\tRET\n",
			"d/d.go":        "package d\n",
			"main.go":       "package main\n\nimport \"example.com/a/p\"\n\nfunc main() { p.Y() }\n",
			"p/include.h":   "// CALL ·commented(SB)\n",
			"p/comments.go": "package p\n\nfunc commented() {}\n",
		}
	}

	const decls = "func gone() {}\n\nfunc Y()\n\nvar word = 1\n"

	for name, tc := range map[string]struct{ mark, decl, where string }{
		"a function it calls":      {"func ", "gone", "p/p_amd64.s:2"},
		"a function it implements": {"func ", "Y", "p/p_amd64.s:1"},
		"a variable that it reads": {"var ", "word", "p/p_amd64.s:3"},
	} {
		files := module(decls)
		offset := strings.Index(files["p/p.go"], tc.mark+tc.decl) + len(tc.mark)
		marked := files["p/p.go"][:offset] + "|" + files["p/p.go"][offset:]

		t.Run("rename of "+name, func(t *testing.T) {
			root := writeTree(t, files)
			c := editor(t, root)
			path := filepath.Join(root, "p/p.go")

			r := renameAt(t, c, cursor(t, path, files["p/p.go"], tc.mark+tc.decl), "went")
			if r.Error == nil || !strings.Contains(r.Error.Message, tc.where) {
				t.Errorf("got %s %v, want a refusal naming %s", r.Result, r.Error, tc.where)
			}
		})

		t.Run("move of "+name, func(t *testing.T) {
			m := module(decls)
			m["p/p.go"] = marked
			p := prompted(t, m)

			contains(t, "reason", moveRefusal(t, p, "example.com/a/d"), tc.where)
		})

		if tc.mark != "func " {
			continue
		}

		t.Run("a context for "+name, func(t *testing.T) {
			m := module(decls)
			m["p/p.go"] = marked

			c, actions, _, _ := offeredAt(t, addContextKind, m)
			if len(actions) != 1 {
				t.Fatalf("offered %v", titles(actions))
			}

			r := c.ask(t, "codeAction/resolve", actions[0])
			if r.Error == nil || !strings.Contains(r.Error.Message, tc.where) {
				t.Errorf("got %s %v, want a refusal naming %s", r.Result, r.Error, tc.where)
			}
		})
	}
}

func TestServe_ASafeDeleteDoesNotTakeAMethodForTheAssemblyFunctionOfItsName(t *testing.T) {
	c, actions, _, _ := offeredAt(t, safeDeleteKind, map[string]string{
		"a.go":      "package a\n\nfunc Sum()\n\ntype V int\n\nfunc (V) |Sum() {}\n",
		"a_amd64.s": "TEXT ·Sum(SB), 0, $0-0\n\tRET\n",
	}, "delete")

	r := c.ask(t, "codeAction/resolve", actions[0])
	if r.Error != nil {
		t.Error(r.Error.Message)
	}
}
