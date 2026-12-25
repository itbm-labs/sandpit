//go:build !unix

package main

import "os/exec"

// ownGroup does nothing: the recorder runs only on Linux.
func ownGroup(*exec.Cmd) {}
