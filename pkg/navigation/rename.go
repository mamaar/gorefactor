package navigation

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	gotypes "go/types"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mamaar/gorefactor/pkg/analysis"
)

// TargetKind says which rename a name takes.
type TargetKind int

const (
	LocalName     TargetKind = iota // declared inside a file, imports included
	PackageSymbol                   // a package-level function, type, variable or constant
	MethodName
	FieldName
	PackageName // at a package clause
)

// Target is a name that can be renamed.
type Target struct {
	Kind TargetKind
	Name string
	At   Location // where it was asked about
	// Declared is where it is declared, at the clause for a package.
	Declared Location
	// Type is the package-level type that declares a method or field, empty for
	// a field of another struct type.
	Type string
}

// Dir is the directory of the package that declares the target.
func (t *Target) Dir() string { return filepath.Dir(t.Declared.Path) }

// ErrNotIncluded reports a file that is of no package.
var ErrNotIncluded = errors.New("no package includes")

// ErrNotRenameable reports a name that Go, or where it is declared, keeps.
var ErrNotRenameable = errors.New("cannot rename this")

func keeps(format string, args ...any) error {
	return &notRenameable{fmt.Sprintf(format, args...)}
}

type notRenameable struct{ reason string }

func (e *notRenameable) Error() string        { return e.reason }
func (e *notRenameable) Is(target error) bool { return target == ErrNotRenameable }

// Renameable returns what a rename at offset of the file at path would rename.
// It is ErrNotRenameable, saying why, when there is no such name.
func (s *Snapshot) Renameable(ctx context.Context, path string, offset int) (*Target, error) {
	n := s.n

	src, done, err := n.source(ctx, path)
	if err != nil {
		return nil, err
	}
	defer done()

	if src.dep != nil {
		return nil, keeps("cannot rename in %s: it is outside the workspace", filepath.Base(path))
	}

	t, err := n.target(src, offset)
	if errors.Is(err, ErrNoIdentifier) {
		return nil, keeps("there is no name here to rename")
	}

	if err != nil {
		return nil, err
	}

	if !n.owns(t.Declared.Path) {
		return nil, keeps("cannot rename %s: it is declared outside the workspace", t.Name)
	}

	return t, nil
}

// owns reports whether the file at path is of a package of the workspace.
func (n *Navigator) owns(path string) bool {
	m := n.moduleOf(path)
	return m != nil && !analysis.InSkippedDir(m.dir, filepath.Dir(path))
}

func (n *Navigator) target(src *source, offset int) (*Target, error) {
	if src.clauseAt(offset) {
		at := src.span(src.file.Name)

		switch name := src.file.Name.Name; {
		case name == "main":
			return nil, keeps("cannot rename package main: a command keeps that name")
		case strings.HasSuffix(name, "_test") && strings.HasSuffix(src.path(), "_test.go"):
			return nil, keeps("cannot rename an external test package: rename the package it tests")
		default:
			return &Target{Kind: PackageName, Name: name, At: at, Declared: at}, nil
		}
	}

	spec := src.importAt(offset)
	if spec != nil {
		return src.importTarget(spec)
	}

	id, err := src.identAt(offset)
	if err != nil {
		return nil, err
	}

	if id.Name == "_" {
		return nil, keeps("_ cannot be renamed")
	}

	// Uses first: an embedded field is named after its type, which is renamed.
	obj := src.info.Uses[id]
	if obj == nil {
		obj = src.info.Defs[id]
	}

	if obj == nil {
		at, err := src.typeSwitchVar(id)
		if err != nil {
			return nil, keeps("cannot rename %s: it does not resolve", id.Name)
		}

		return &Target{Kind: LocalName, Name: id.Name, At: at, Declared: at}, nil
	}

	v, ok := obj.(*gotypes.Var)
	if ok && v.Embedded() {
		obj = typeNameOf(v)
	}

	if isBuiltin(obj) {
		return nil, keeps("cannot rename %s: it is a builtin", obj.Name())
	}

	declared, err := src.locate(obj)
	if err != nil {
		return nil, err
	}

	t := &Target{Name: id.Name, At: src.span(id), Declared: declared}

	return t, n.classify(src, obj, t)
}

// importTarget is the name an import that writes none declares, at its path.
func (s *source) importTarget(spec *ast.ImportSpec) (*Target, error) {
	obj := s.info.Implicits[spec]
	if spec.Name != nil || obj == nil {
		return nil, keeps("cannot rename an import path")
	}

	at := s.span(spec.Path)

	return &Target{Kind: LocalName, Name: obj.Name(), At: at, Declared: at}, nil
}

// typeNameOf returns the declared name of the type the field v embeds, or v.
func typeNameOf(v *gotypes.Var) gotypes.Object {
	t := v.Type()

	ptr, ok := t.(*gotypes.Pointer)
	if ok {
		t = ptr.Elem()
	}

	switch t := t.(type) {
	case *gotypes.Named:
		return t.Origin().Obj()
	case *gotypes.Alias:
		return t.Obj()
	case *gotypes.Basic:
		return gotypes.Universe.Lookup(t.Name())
	}

	return v
}

// classify sets the kind of t, which names obj, and the type of a member.
func (n *Navigator) classify(src *source, obj gotypes.Object, t *Target) error {
	switch obj := obj.(type) {
	case *gotypes.Label, *gotypes.PkgName:
		t.Kind = LocalName
		return nil
	case *gotypes.Func:
		recv := obj.Signature().Recv()
		if recv != nil {
			return methodTarget(recv.Type(), t)
		}
	case *gotypes.Var:
		if obj.IsField() {
			return n.fieldTarget(t)
		}
	}

	switch {
	case obj.Parent() != nil && obj.Parent() != obj.Pkg().Scope():
		t.Kind = LocalName
	case obj.Name() == "init" && isFunc(obj):
		return keeps("cannot rename init: Go runs it by that name")
	case obj.Name() == "main" && obj.Pkg().Name() == "main":
		return keeps("cannot rename main: a command starts there")
	default:
		t.Kind = PackageSymbol
	}

	return nil
}

func isFunc(obj gotypes.Object) bool {
	_, ok := obj.(*gotypes.Func)
	return ok
}

func methodTarget(recv gotypes.Type, t *Target) error {
	ptr, ok := recv.(*gotypes.Pointer)
	if ok {
		recv = ptr.Elem()
	}

	named, ok := recv.(*gotypes.Named)
	if !ok {
		return keeps("cannot rename %s: methods of unnamed interfaces are not supported", t.Name)
	}

	decl := named.Obj()
	if decl.Pkg() != nil && decl.Parent() != nil && decl.Parent() != decl.Pkg().Scope() {
		return keeps("cannot rename %s: it is a method of an interface declared inside a function, which is not supported", t.Name)
	}

	t.Kind, t.Type = MethodName, named.Origin().Obj().Name()

	return nil
}

// fieldTarget finds the package-level struct type that writes the field of t.
func (n *Navigator) fieldTarget(t *Target) error {
	content, err := n.open.ReadFile(t.Declared.Path)
	if err != nil {
		return fmt.Errorf("read the declaration: %w", err)
	}

	fset := token.NewFileSet()

	file, err := parser.ParseFile(fset, t.Declared.Path, content, parser.SkipObjectResolution)
	if file == nil {
		return fmt.Errorf("parse the declaration: %w", err)
	}

	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok {
			continue
		}

		for _, spec := range gen.Specs {
			ts, ok := spec.(*ast.TypeSpec)
			if !ok {
				continue
			}

			st, ok := ts.Type.(*ast.StructType)
			if ok && writesField(fset, st, t.Declared.Offset) {
				t.Kind, t.Type = FieldName, ts.Name.Name
				return nil
			}
		}
	}

	t.Kind = FieldName

	return nil
}

func writesField(fset *token.FileSet, st *ast.StructType, offset int) bool {
	return slices.ContainsFunc(st.Fields.List, func(f *ast.Field) bool {
		return slices.ContainsFunc(f.Names, func(name *ast.Ident) bool { return fset.Position(name.Pos()).Offset == offset })
	})
}

// Overlay returns the unsaved text of the open files.
func (s *Snapshot) Overlay() analysis.Overlay { return maps.Clone(s.n.open) }

// ModuleRoots returns the directories of the modules that are searched.
func (s *Snapshot) ModuleRoots() []string {
	roots := make([]string, len(s.n.modules))
	for i, m := range s.n.modules {
		roots[i] = m.dir
	}

	return roots
}
