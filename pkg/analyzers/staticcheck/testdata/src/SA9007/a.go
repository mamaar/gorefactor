package a

import "os"

func f(sub string) {
	os.RemoveAll(os.TempDir()) // want `trying to delete the directory os.TempDir returns`

	d := os.TempDir()
	defer os.RemoveAll(d) // want `trying to delete the directory os.TempDir returns`

	h, _ := os.UserHomeDir()
	os.RemoveAll(h) // want `trying to delete the directory os.UserHomeDir returns`

	c, err := os.UserCacheDir()
	if err == nil {
		os.RemoveAll(c) // want `trying to delete the directory os.UserCacheDir returns`
	}

	g, _ := os.UserConfigDir()
	g += sub
	os.RemoveAll(g)

	e := os.TempDir()
	if sub != "" {
		e = sub
	}

	os.RemoveAll(e)
	os.RemoveAll(sub)
}
