//go:build go1.23

package a

import (
	"fmt"
	"log"
	"os"
	"testing"
)

const harmless = "done"

func f(s string, t *testing.T, l *log.Logger) {
	fmt.Printf(s)              // want `printf-style function with dynamic format string and no further arguments`
	_ = fmt.Sprintf(s)         // want `dynamic format string`
	_ = fmt.Errorf(s)          // want `dynamic format string`
	fmt.Fprintf(os.Stderr, s)  // want `dynamic format string`
	log.Printf(s)              // want `dynamic format string`
	l.Fatalf(s)                // want `dynamic format string`
	t.Errorf(s)                // want `dynamic format string`
	fmt.Printf(harmless)
	fmt.Printf("x")
	fmt.Printf("%s", s)
	fmt.Printf(s, 1)
	fmt.Print(s)
}
