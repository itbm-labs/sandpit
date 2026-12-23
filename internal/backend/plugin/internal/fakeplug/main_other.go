//go:build !unix

// Command fakeplug is a driver plug-in for the tests of package plugin.
// The tests that use it run only on Unix.
package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, "fakeplug: this program runs only on Unix")
	os.Exit(1)
}
