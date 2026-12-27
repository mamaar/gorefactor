package a

import "os"

func f(sub string) {
	os.RemoveAll(os.TempDir()) // want `trying to delete the directory os.TempDir returns`

	d := os.TempDir() // want `trying to delete the directory os.TempDir returns`
	defer os.RemoveAll(d)

	h, _ := os.UserHomeDir() // want `trying to delete the directory os.UserHomeDir returns`
	os.RemoveAll(h)

	c, err := os.UserCacheDir() // want `trying to delete the directory os.UserCacheDir returns`
	if err == nil {
		os.RemoveAll(c)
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
