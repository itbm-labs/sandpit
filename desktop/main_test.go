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

func TestRefusesRemoteHost(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"--host", "ssh://me@build.example.com"}, &out, &errOut); code != 2 ||
		!strings.Contains(errOut.String(), "the --host value is a remote daemon") || !strings.Contains(errOut.String(), "only to the local daemon") {
		t.Fatalf("--host ssh:// = %d, %q", code, errOut.String())
	}
	if strings.Contains(errOut.String(), "build.example.com") {
		t.Fatalf("the error quotes the host: %q", errOut.String())
	}
	errOut.Reset()
	t.Setenv("SANDPIT_HOST", "TCP://build.example.com:7443")
	if code := run(nil, &out, &errOut); code != 2 || !strings.Contains(errOut.String(), "Unset SANDPIT_HOST") {
		t.Fatalf("SANDPIT_HOST tcp:// = %d, %q", code, errOut.String())
	}
	if strings.Contains(errOut.String(), "build.example.com") {
		t.Fatalf("the error quotes the host: %q", errOut.String())
	}
	// The name of a saved host of the CLI is a remote daemon too.
	errOut.Reset()
	t.Setenv("SANDPIT_HOST", "buildbox")
	if code := run(nil, &out, &errOut); code != 2 || !strings.Contains(errOut.String(), "SANDPIT_HOST is a remote daemon") {
		t.Fatalf("SANDPIT_HOST buildbox = %d, %q", code, errOut.String())
	}
	if strings.Contains(errOut.String(), "buildbox") {
		t.Fatalf("the error quotes the host: %q", errOut.String())
	}
}
