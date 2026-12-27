package lsp

import (
	"fmt"
	"io"
	"testing"
)

func TestServe_AMessageThatCannotBeDecodedIsAnsweredAndPassedOver(t *testing.T) {
	root, _ := writeModule(t, "package a\n")
	c := connect(t)
	c.start(t, root)

	for _, body := range []string{"{", `{"jsonrpc":"2.0","id":7,"method":5}`} {
		_, err := io.WriteString(c.in, frame(body))
		if err != nil {
			t.Fatal(err)
		}

		r := c.receive(t)
		if r.Error == nil || r.Error.Code != -32700 {
			t.Errorf("%s: %+v", body, r)
		}
	}

	r := c.ask(t, "shutdown", nil)
	if r.Error != nil {
		t.Error(r.Error)
	}
}

func frame(body string) string { return fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(body), body) }
