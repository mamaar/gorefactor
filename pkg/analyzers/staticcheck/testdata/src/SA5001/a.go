package a

import (
	"net/http"
	"os"
)

type closer struct{}

func (closer) Close() error { return nil }

func open() (*closer, error) { return nil, nil }

func both() (closer, error) { return closer{}, nil }

func f(s string) error {
	file, err := os.Open(s)
	defer file.Close() // want `should check error returned from os.Open before deferring file.Close`
	if err != nil {
		return err
	}

	c, err := open()
	defer c.Close() // want `should check error returned from open before deferring c.Close`
	if err != nil {
		return err
	}

	// go vet's httpresponse reports this one.
	resp, err := http.Get(s)
	defer resp.Body.Close()
	if err != nil {
		return err
	}

	g, err := os.Open(s)
	if err != nil {
		return err
	}
	defer g.Close()

	h, _ := os.Open(s)
	defer h.Close()

	i, err := os.Open(s)
	defer i.Close() // want `should check error returned from os.Open before deferring i.Close`

	v, err := both()
	defer v.Close() // want `should check error returned from both before deferring v.Close`

	return err
}
