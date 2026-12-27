package a

import (
	"fmt"
	"log"
	"os"
	"testing"
)

func f(t *testing.T, tb testing.TB, l *log.Logger) {
	log.Panic(fmt.Sprintf("%d", 1))             // want `should use log.Panicf\(...\) instead of log.Panic\(fmt.Sprintf\(...\)\)`
	log.Println(fmt.Sprintf("%d", 1))           // want `should use log.Printf.*Sprintf\(...\)\)$`
	l.Fatal(fmt.Sprintf("%d", 1))               // want `should use l.Fatalf`
	fmt.Println(fmt.Sprintf("%d", 1))           // want `should use fmt.Printf\(...\) instead of fmt.Println\(fmt.Sprintf\(...\)\), and end the format with a newline`
	fmt.Sprint(fmt.Sprintf("%d", 1))            // want `should use fmt.Sprintf`
	fmt.Fprint(os.Stdout, fmt.Sprintf("%d", 1)) // want `should use fmt.Fprintf`
	fmt.Fprintln(os.Stdout, fmt.Sprintf("%d", 1)) // want `should use fmt.Fprintf.*end the format with a newline`
	t.Log(fmt.Sprintf("%d", 1))                 // want `should use t.Logf`
	tb.Skip(fmt.Sprintf("%d", 1))               // want `should use tb.Skipf`
	log.Print("x", fmt.Sprintf("%d", 1))
	log.Print(fmt.Sprint(1))
}
