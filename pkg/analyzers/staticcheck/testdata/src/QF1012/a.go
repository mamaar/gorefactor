package a

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"strings"
)

type onlyString struct{}

func (onlyString) WriteString(s string) (int, error) { return 0, nil }

func f(w io.Writer, o onlyString, sb *strings.Builder, bb bytes.Buffer) {
	w.Write([]byte(fmt.Sprintf("%d", 1)))          // want `Use fmt.Fprintf\(...\) instead of Write\(\[\]byte\(fmt.Sprintf\(...\)\)\)`
	sb.WriteString(fmt.Sprint(1))                  // want `Use fmt.Fprint\(...\) instead of WriteString\(fmt.Sprint\(...\)\)`
	bb.WriteString(fmt.Sprintln(1))                // want `Use fmt.Fprintln`
	_, _ = os.Stdout.WriteString(fmt.Sprintf("a")) // want `Use fmt.Fprintf`
	defer sb.Write([]byte(fmt.Sprint("a")))        // want `Use fmt.Fprint`
	io.WriteString(w, fmt.Sprintf("%d", 1))
	o.WriteString(fmt.Sprintf("%d", 1))
	sb.WriteString(fmt.Sprintf("a") + "b")
}
