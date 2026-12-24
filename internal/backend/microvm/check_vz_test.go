//go:build linux || darwin

package microvm

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

// elfHeader returns the 64-byte header of a little-endian ELF64 file with
// no sections and no program headers.
func elfHeader(typ elfType, machine uint16) []byte {
	b := []byte{0x7f, 'E', 'L', 'F', 2, 1, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0}
	le := binary.LittleEndian
	b = le.AppendUint16(b, uint16(typ))
	b = le.AppendUint16(b, machine)
	b = le.AppendUint32(b, 1)    // e_version
	b = le.AppendUint64(b, 0)    // e_entry
	b = le.AppendUint64(b, 0)    // e_phoff
	b = le.AppendUint64(b, 0)    // e_shoff
	b = le.AppendUint32(b, 0)    // e_flags
	b = le.AppendUint16(b, 64)   // e_ehsize
	b = le.AppendUint16(b, 56)   // e_phentsize
	b = le.AppendUint16(b, 0)    // e_phnum
	b = le.AppendUint16(b, 64)   // e_shentsize
	b = le.AppendUint16(b, 0)    // e_shnum
	return le.AppendUint16(b, 0) // e_shstrndx
}

type elfType uint16

const (
	elfRel  elfType = 1
	elfExec elfType = 2
	// The ELF machine numbers.
	machineAArch64 = 183
	machineX86_64  = 62
)

// kernelImage returns the start of an uncompressed arm64 kernel image.
func kernelImage() []byte {
	b := make([]byte, 64)
	copy(b[arm64ImageMagicOffset:], arm64ImageMagic)
	return b
}

// bzImage returns the start of an x86-64 kernel in the bzImage format.
func bzImage() []byte {
	b := make([]byte, 1024)
	b[bootFlagOffset], b[bootFlagOffset+1] = 0x55, 0xaa
	copy(b[bzHeaderMagicOffset:], bzHeaderMagic)
	return b
}

// vzGuestFiles returns the start of a guest kernel and of a guest program
// for the architecture arch.
func vzGuestFiles(arch string) (kernel, program []byte) {
	if arch == "amd64" {
		return bzImage(), elfHeader(elfExec, machineX86_64)
	}
	return kernelImage(), elfHeader(elfExec, machineAArch64)
}

func writeFile(t *testing.T, p string, data []byte, mode os.FileMode) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, data, mode); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestCheckGuestBinary(t *testing.T) {
	dir := t.TempDir()
	good := writeFile(t, filepath.Join(dir, "good"), elfHeader(elfExec, machineAArch64), 0o755)
	if err := checkGuestBinaryArch(good, "arm64"); err != nil {
		t.Errorf("an arm64 program: %v", err)
	}
	for name, data := range map[string][]byte{
		"x86":    elfHeader(elfExec, machineX86_64),
		"object": elfHeader(elfRel, machineAArch64),
		"macho":  {0xcf, 0xfa, 0xed, 0xfe, 0x0c, 0x00, 0x00, 0x01},
		"script": []byte("#!/bin/sh\n"),
		"empty":  nil,
	} {
		p := writeFile(t, filepath.Join(dir, name), data, 0o755)
		if err := checkGuestBinaryArch(p, "arm64"); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	if err := checkGuestBinaryArch(filepath.Join(dir, "none"), "arm64"); err == nil {
		t.Error("a missing file: no error")
	}
}

func TestCheckKernelImage(t *testing.T) {
	dir := t.TempDir()
	if err := checkKernelImage(writeFile(t, filepath.Join(dir, "Image"), kernelImage(), 0o644)); err != nil {
		t.Errorf("an arm64 kernel image: %v", err)
	}
	gz := append([]byte{0x1f, 0x8b, 8, 0}, make([]byte, 100)...)
	for name, data := range map[string][]byte{"gzip": gz, "short": []byte("ARM\x64"), "empty": nil} {
		if err := checkKernelImage(writeFile(t, filepath.Join(dir, name), data, 0o644)); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	if err := checkKernelImage(filepath.Join(dir, "none")); err == nil {
		t.Error("a missing file: no error")
	}
}

func TestCheckVZKernel(t *testing.T) {
	dir := t.TempDir()
	image := writeFile(t, filepath.Join(dir, "Image"), kernelImage(), 0o644)
	bz := writeFile(t, filepath.Join(dir, "bzImage"), bzImage(), 0o644)
	vmlinux := writeFile(t, filepath.Join(dir, "vmlinux"), append(elfHeader(elfExec, machineX86_64), make([]byte, 1024)...), 0o644)
	noFlag := bzImage()
	noFlag[bootFlagOffset] = 0
	bad := writeFile(t, filepath.Join(dir, "noflag"), noFlag, 0o644)
	short := writeFile(t, filepath.Join(dir, "short"), bzImage()[:bzHeaderMagicOffset], 0o644)
	for _, c := range []struct {
		path, arch string
		ok         bool
	}{
		{image, "arm64", true},
		{bz, "amd64", true},
		{image, "amd64", false},
		{bz, "arm64", false},
		{vmlinux, "amd64", false},
		{bad, "amd64", false},
		{short, "amd64", false},
		{filepath.Join(dir, "none"), "amd64", false},
		{image, "riscv64", false},
	} {
		if err := checkVZKernel(c.path, c.arch); (err == nil) != c.ok {
			t.Errorf("%s for %s: %v", filepath.Base(c.path), c.arch, err)
		}
	}
	if VZKernelName("arm64") != "Image" || VZKernelName("amd64") != "bzImage" {
		t.Errorf("kernel names %q and %q", VZKernelName("arm64"), VZKernelName("amd64"))
	}
}

func TestParseVZProbe(t *testing.T) {
	r, err := parseVZProbe([]byte(`{"macos":"15.1","seatbelt":"bad"}` + "\n"))
	if err != nil || r.MacOS != "15.1" || r.Seatbelt != "bad" || r.OK() {
		t.Fatalf("%+v %v", r, err)
	}
	r, err = parseVZProbe([]byte(`{"macos":"15.1"}`))
	if err != nil || !r.OK() {
		t.Fatalf("%+v %v", r, err)
	}
	for _, bad := range []string{"", "not json", "null", " null\n", `{"vz":""} {"vz":""}`, `["x"]`, `{"macos":` + strings.Repeat(" ", maxProbeOutput) + `"x"}`} {
		if _, err := parseVZProbe([]byte(bad)); err == nil {
			t.Errorf("%.40q: no error", bad)
		} else if strings.Contains(err.Error(), "not json") {
			t.Errorf("the error quotes the output: %v", err)
		}
	}
}

// FuzzParseVZProbe checks that parseVZProbe never panics and keeps its
// size limit. The output of the probe comes from a helper process.
func FuzzParseVZProbe(f *testing.F) {
	f.Add([]byte(`{"macos":"15.1","vz":"","config":"x","seatbelt":"y"}`))
	f.Add([]byte(`{}{}`))
	f.Add([]byte("\xff"))
	f.Add([]byte("null"))
	f.Fuzz(func(t *testing.T, data []byte) {
		r, err := parseVZProbe(data)
		if err != nil {
			if r != (vmmconf.VZProbeResult{}) {
				t.Fatalf("a result with an error: %+v", r)
			}
			return
		}
		if len(data) > maxProbeOutput {
			t.Fatal("the size limit does not apply")
		}
		if bytes.Count(data, []byte("{")) == 0 {
			t.Fatalf("a result from %q", data)
		}
	})
}
