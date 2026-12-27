package a

import (
	"io/fs"
	"os"
)

func own(name string, mode os.FileMode) {}

func f(s string) {
	os.Mkdir(s, 644)          // want `file mode '644' evaluates to 01204; did you mean '0644'\?`
	os.MkdirAll(s, 755)       // want `file mode '755'`
	os.WriteFile(s, nil, 600) // want `file mode '600'`
	os.Chmod(s, 777)          // want `file mode '777'`
	own(s, 644)               // want `file mode '644'`
	os.Mkdir(s, 0644)
	os.Mkdir(s, 0o755)
	os.Mkdir(s, 0x1ff)
	os.Mkdir(s, 0)
	os.Mkdir(s, 420)
	os.Mkdir(s, 1000)
	os.Mkdir(s, 7)
	_ = fs.FileMode(644) // want `file mode '644'`
}
