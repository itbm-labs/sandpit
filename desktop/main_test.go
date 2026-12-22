package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestFlags(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"--version"}, &out, &errOut); code != 0 || !strings.HasPrefix(out.String(), "sandpit-desktop ") {
		t.Fatalf("--version = %d, %q", code, out.String())
	}
	out.Reset()
	if code := run([]string{"--help"}, &out, &errOut); code != 0 || !strings.Contains(errOut.String(), "--hidden") {
		t.Fatalf("--help = %d, %q", code, errOut.String())
	}
	errOut.Reset()
	if code := run([]string{"extra"}, &out, &errOut); code != 2 || !strings.Contains(errOut.String(), "unknown argument") {
		t.Fatalf("extra argument = %d, %q", code, errOut.String())
	}
	if code := run([]string{"--nope"}, &out, &errOut); code != 2 {
		t.Fatalf("unknown flag = %d", code)
	}
}
