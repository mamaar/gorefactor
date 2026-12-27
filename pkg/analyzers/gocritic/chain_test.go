package gocritic_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"strings"
	"testing"
	"time"

	"golang.org/x/tools/go/analysis"

	"github.com/mamaar/gorefactor/pkg/analyzers/gocritic"
)

func TestALongChainOfOperandsIsQuick(t *testing.T) {
	src := "package a\n\nfunc f(x int) bool {\n\treturn x > 0" + strings.Repeat(" &&\n\t\tx != 1", 3000) + "\n}\n"
	fset := token.NewFileSet()

	file, err := parser.ParseFile(fset, "a.go", src, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}

	info := &types.Info{
		Types: make(map[ast.Expr]types.TypeAndValue),
		Defs:  make(map[*ast.Ident]types.Object),
		Uses:  make(map[*ast.Ident]types.Object),
	}

	pkg, err := (&types.Config{}).Check("a", fset, []*ast.File{file}, info)
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)

	go func() {
		_, err := gocritic.Analyzer.Run(&analysis.Pass{
			Fset: fset, Files: []*ast.File{file}, Pkg: pkg, TypesInfo: info,
			Report: func(analysis.Diagnostic) {},
		})
		done <- err
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the chain takes too long")
	}
}
