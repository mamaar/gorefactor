package p

import "context"

type Handler interface{ Handle(n int) }

func Unread(a, b int) int { return a } // want `parameter b of Unread is never read: remove it with change_signature {"function_name":"Unread","source_file":"p/p.go","subcommand":"remove_param","params":\[{"name":"a","type":"int"}\]}`

func Only(a int) {} // want `parameter a of Only is never read: remove it with change_signature {"function_name":"Only","source_file":"p/p.go","subcommand":"remove_param","params":\[\]}`

func Blank(_ int) {} // want `parameter 1 of Blank is never read: remove it with change_signature`

// The signature is fixed by its use as a value.
func Value(a int, b int) {} // want `parameter a of Value is never read: rename it to _` `parameter b of Value is never read: rename it to _`

var _ = Value

func BlankValue(_ int) {}

var _ = BlankValue

type T struct{}

func (T) Handle(n int) {} // want `parameter n of T.Handle is never read: remove it with change_signature {"function_name":"T.Handle","source_file":"p/p.go","subcommand":"remove_param","params":\[\],"propagate":true}`

func (T) Write(b []byte) (int, error) { return 0, nil } // want `parameter b of T.Write is never read: rename it to _`

func Same(a int, deep bool) int { // want `every call of Same passes true for deep: drop the parameter`
	if deep {
		return a
	}

	return 0
}

func Kept(a int) {} //nolint:unusedparam // API

// ctxbackground reports this one, and its fix uses the parameter.
func Root(ctx context.Context) context.Context { return context.Background() }

func NoRoot(ctx context.Context) {} // want `parameter ctx of NoRoot is never read: rename it to _`

var _ = NoRoot
