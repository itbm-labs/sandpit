package krun

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/vmm/vmspec"
)

// upstreamHeaderSHA256 is the SHA-256 of include/libkrun.h at libkrun tag
// v1.19.8.
const upstreamHeaderSHA256 = "ff292fc436503f12b2b9149531fbeabea8efef21388afd867586c8888d49210e"

// TestHeaderUnchanged checks that the vendored header is the v1.19.8 file
// with only the Sandpit comment added at the top.
func TestHeaderUnchanged(t *testing.T) {
	data, err := os.ReadFile("include/libkrun.h")
	if err != nil {
		t.Fatal(err)
	}
	end := bytes.Index(data, []byte("*/\n"))
	if !bytes.HasPrefix(data, []byte("/*\n * Sandpit vendors this file")) || end < 0 {
		t.Fatal("the header does not start with the Sandpit comment")
	}
	sum := sha256.Sum256(data[end+3:])
	if got := hex.EncodeToString(sum[:]); got != upstreamHeaderSHA256 {
		t.Fatalf("SHA-256 of the upstream part is %s, want %s", got, upstreamHeaderSHA256)
	}
	if !bytes.Contains(data[:end], []byte(upstreamHeaderSHA256)) {
		t.Error("the Sandpit comment does not give the upstream SHA-256")
	}
}

func TestCheckLibPath(t *testing.T) {
	for _, p := range []string{"", "libkrun.so.1", "./libkrun.so.1", "lib/libkrun.so.1", "/usr/lib/../lib/libkrun.so.1", "/usr/lib//libkrun.so.1", "/usr/lib/libkrun.so.1\x00"} {
		if err := checkLibPath("libkrun", p); err == nil {
			t.Errorf("checkLibPath(%q) accepted the path", p)
		}
	}
	if err := checkLibPath("libkrun", "/usr/lib/sandpit/libkrun.so.1"); err != nil {
		t.Error(err)
	}
}

func TestCheckVM(t *testing.T) {
	good := func() *vmspec.VM {
		return &vmspec.VM{
			CPUs: 1, MemoryMiB: 512, BootDir: "/b", InitPath: "/i",
			Agent: vmspec.Agent{Port: 1024, Socket: "/a.sock"},
		}
	}
	if err := checkVM(good()); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name string
		edit func(*vmspec.VM)
		want string
	}{
		{"invalid", func(v *vmspec.VM) { v.CPUs = 0 }, "CPUs"},
		{"no init", func(v *vmspec.VM) { v.InitPath = "" }, "init_path"},
		{"kernel", func(v *vmspec.VM) { v.Kernel = "/k" }, "libkrunfw"},
	} {
		v := good()
		tt.edit(v)
		if err := checkVM(v); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: checkVM() = %v, want an error with %q", tt.name, err, tt.want)
		}
	}
	if err := checkVM(nil); err == nil {
		t.Error("checkVM(nil) gave no error")
	}
}
