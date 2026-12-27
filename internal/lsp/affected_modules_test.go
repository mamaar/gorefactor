package lsp

import (
	"path/filepath"
	"testing"
)

func TestServe_AnEditShowsInAnOpenFileOfAnotherModule(t *testing.T) {
	const (
		declared = "package lib\n\nvar V = 1\n"
		use      = "package app\n\nimport \"example.com/lib\"\n\nvar _ int = lib.V\n"
		required = "module example.com/app\n\ngo 1.24\n\nrequire example.com/lib v0.0.0\n"
		library  = "module example.com/lib\n\ngo 1.24\n"
	)

	for name, files := range map[string]map[string]string{
		"replace": {
			"app/go.mod": required + "\nreplace example.com/lib => ../lib\n",
			"lib/go.mod": library,
		},
		"go.work": {
			"go.work":    "go 1.24\n\nuse (\n\t./app\n\t./lib\n\t./zz\n)\n",
			"app/go.mod": "module example.com/app\n\ngo 1.24\n",
			"lib/go.mod": library,
		},
		"replaced by a folder of another module path": {
			"app/go.mod": required + "\nreplace example.com/lib => ../lib\n",
			"lib/go.mod": "module example.com/fork\n\ngo 1.24\n",
		},
	} {
		t.Run(name, func(t *testing.T) {
			files["app/app.go"], files["lib/lib.go"] = use, declared
			files["zz/go.mod"], files["zz/zz.go"] = "module example.com/zz\n\ngo 1.24\n", marker
			root := writeFiles(t, files)
			path, imported := filepath.Join(root, "app/app.go"), filepath.Join(root, "lib/lib.go")
			c := editor(t, root)

			c.didOpen(t, imported, declared)
			c.didOpen(t, path, use)
			c.publishedFor(t, path, clean)
			c.settled(t, root, 0)

			c.change(t, imported, "package lib\n\nvar V = \"\"\n")
			c.publishedFor(t, path, mentions("cannot use"))
			c.settled(t, root, 1)

			// The second time the dependent has just been loaded again.
			c.change(t, imported, declared)
			c.publishedFor(t, path, clean)
		})
	}
}
