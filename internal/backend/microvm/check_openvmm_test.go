//go:build linux || darwin

package microvm

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

// The tests of the openvmm parts that do not need Windows. They run on
// Linux and macOS; check_windows_test.go has the tests that need Windows.

func TestParseOpenVMMProbe(t *testing.T) {
	r, err := parseOpenVMMProbe([]byte(`{"whp":"","openvmm":"","version":"openvmm 0.1.0","boot":"no","jail":""}` + "\r\n"))
	if err != nil || r.Version != "openvmm 0.1.0" || r.Boot != "no" || r.OK() {
		t.Fatalf("%+v %v", r, err)
	}
	r, err = parseOpenVMMProbe([]byte(`{"version":"1"}`))
	if err != nil || !r.OK() {
		t.Fatalf("%+v %v", r, err)
	}
	for _, bad := range []string{"", "not json", "null", " null\n", `{"whp":""} {"whp":""}`, `["x"]`, `{"whp":1}`,
		`{"jail":` + strings.Repeat(" ", maxProbeOutput) + `"x"}`} {
		if _, err := parseOpenVMMProbe([]byte(bad)); err == nil {
			t.Errorf("%.40q: no error", bad)
		} else if strings.Contains(err.Error(), "not json") {
			t.Errorf("the error quotes the output: %v", err)
		}
	}
}

// FuzzParseOpenVMMProbe checks that parseOpenVMMProbe never panics and
// keeps its size limit, and that openVMMProbeProblems gives only cleaned
// text. The output of the probe comes from a jailed helper process.
func FuzzParseOpenVMMProbe(f *testing.F) {
	f.Add([]byte(`{"whp":"WHvCreatePartition failed","openvmm":"","version":"openvmm 0.1","boot":"x","jail":"y"}`))
	f.Add([]byte(`{}{}`))
	f.Add([]byte("\xff"))
	f.Add([]byte("null"))
	f.Add([]byte(`{"boot":"line\nnext\u202e\u0007"}`))
	f.Add([]byte(`{"Boot":"\u0000"}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		r, err := parseOpenVMMProbe(data)
		if err != nil {
			if r != (vmmconf.OpenVMMProbeResult{}) {
				t.Fatalf("a result with an error: %+v", r)
			}
			return
		}
		if len(data) > maxProbeOutput {
			t.Fatal("the size limit does not apply")
		}
		if !bytes.Contains(data, []byte("{")) {
			t.Fatalf("a result from %q", data)
		}
		k := &checker{c: backend.Check{Details: map[string]string{}}}
		openVMMProbeProblems(k, r)
		if r.OK() != (len(k.problems) == 0) {
			t.Fatalf("OK is %v with the problems %q", r.OK(), k.problems)
		}
		for _, s := range append(k.problems, k.c.Details["openvmm_version"]) {
			if s != cleanText(s, len(s)+3) {
				t.Fatalf("text that is not clean: %q", s)
			}
		}
		if v := k.c.Details["openvmm_version"]; len(v) > 64+3 {
			t.Fatalf("a version of %d bytes", len(v))
		}
	})
}

func TestOpenVMMProbeProblems(t *testing.T) {
	k := &checker{c: backend.Check{Details: map[string]string{}}}
	openVMMProbeProblems(k, vmmconf.OpenVMMProbeResult{Version: "openvmm 1.2\x1b[31m"})
	if len(k.problems) != 0 || k.c.Details["probe"] != "ok" || k.c.Details["openvmm_version"] != "openvmm 1.2 [31m" {
		t.Fatalf("%q %v", k.problems, k.c.Details)
	}
	k = &checker{c: backend.Check{Details: map[string]string{}}}
	openVMMProbeProblems(k, vmmconf.OpenVMMProbeResult{WHP: "off", OpenVMM: "gone", Boot: "panic\nat x", Jail: "no job"})
	want := []string{"Windows Hypervisor Platform", "microvm.openvmm_path", "panic at x", "no job"}
	if len(k.problems) != len(want) {
		t.Fatalf("%q", k.problems)
	}
	for i, w := range want {
		if !strings.Contains(k.problems[i], w) {
			t.Errorf("problem %d %q does not have %q", i, k.problems[i], w)
		}
	}
	if _, ok := k.c.Details["probe"]; ok {
		t.Error("probe ok with problems")
	}
}

func TestCheckGuestBinaryArch(t *testing.T) {
	dir := t.TempDir()
	amd := writeFile(t, filepath.Join(dir, "amd"), elfHeader(elfExec, machineX86_64), 0o755)
	arm := writeFile(t, filepath.Join(dir, "arm"), elfHeader(elfExec, machineAArch64), 0o755)
	if err := checkGuestBinaryArch(amd, "amd64"); err != nil {
		t.Errorf("an amd64 program: %v", err)
	}
	if err := checkGuestBinaryArch(arm, "arm64"); err != nil {
		t.Errorf("an arm64 program: %v", err)
	}
	if err := checkGuestBinaryArch(arm, "amd64"); err == nil || !strings.Contains(err.Error(), "linux/amd64") {
		t.Errorf("an arm64 program for amd64: %v", err)
	}
	if err := checkGuestBinaryArch(amd, "riscv64"); err == nil {
		t.Error("riscv64: no error")
	}
}

func TestCheckKernelFor(t *testing.T) {
	dir := t.TempDir()
	vmlinux := writeFile(t, filepath.Join(dir, "vmlinux"), elfHeader(elfExec, machineX86_64), 0o644)
	image := writeFile(t, filepath.Join(dir, "Image"), kernelImage(), 0o644)
	bz := make([]byte, 0x210)
	copy(bz[0x202:], "HdrS") // The header of a bzImage.
	bzImage := writeFile(t, filepath.Join(dir, "bzImage"), bz, 0o644)
	armELF := writeFile(t, filepath.Join(dir, "arm"), elfHeader(elfExec, machineAArch64), 0o644)
	object := writeFile(t, filepath.Join(dir, "obj"), elfHeader(elfRel, machineX86_64), 0o644)
	for _, tt := range []struct {
		p, arch string
		ok      bool
	}{
		{vmlinux, "amd64", true},
		{image, "arm64", true},
		{bzImage, "amd64", false},
		{armELF, "amd64", false},
		{object, "amd64", false},
		{image, "amd64", false},
		{vmlinux, "arm64", false},
		{vmlinux, "riscv64", false},
		{filepath.Join(dir, "none"), "amd64", false},
	} {
		if err := checkKernelFor(tt.p, tt.arch); (err == nil) != tt.ok {
			t.Errorf("%s for %s: %v", filepath.Base(tt.p), tt.arch, err)
		}
	}
}

func TestBootConfigForOpenVMM(t *testing.T) {
	spec := &backend.Spec{ID: "0123456789ab", Name: "box", Mounts: []backend.Mount{{Source: "/src", Destination: "/c/Users/me/src"}}}
	b := bootConfigFor(spec, vmmconf.KindOpenVMM)
	if b.Net.Transport != guestproto.NetTransportVsock || b.Net.MAC == "" {
		t.Fatalf("net %+v", b.Net)
	}
	if err := b.Validate(); err != nil {
		t.Fatal(err)
	}
	if b.Shares[0].Path != "/c/Users/me/src" {
		t.Errorf("share %+v", b.Shares[0])
	}
	for _, kind := range []string{vmmconf.KindLibkrun, vmmconf.KindVZ} {
		if tr := bootConfigFor(spec, kind).Net.Transport; tr != "" {
			t.Errorf("%s: transport %q", kind, tr)
		}
	}
	if bootConfig(spec).Net.Transport != "" {
		t.Error("the helper of this system has the vsock transport")
	}
}

// TestBootConfigAgentOwner checks that only the shares of
// Virtualization.framework get the owner from stage 0.
func TestBootConfigAgentOwner(t *testing.T) {
	spec := &backend.Spec{ID: "0123456789ab", Name: "box", Mounts: []backend.Mount{
		{Source: "/src", Destination: "/src"}, {Source: "/data", Destination: "/data", ReadOnly: true},
	}}
	for _, kind := range []string{vmmconf.KindLibkrun, vmmconf.KindVZ, vmmconf.KindOpenVMM} {
		for _, sh := range bootConfigFor(spec, kind).Shares {
			if sh.AgentOwner != (kind == vmmconf.KindVZ) {
				t.Errorf("%s: share %+v", kind, sh)
			}
		}
	}
}

func TestGuestAbsClean(t *testing.T) {
	for p, want := range map[string]bool{
		"/c/Users/me": true, "/": true, "/a/b": true,
		"/a/../b": false, "/a/": false, "a/b": false, `C:\x`: false, "": false, "//a": false,
	} {
		if got := guestAbsClean(p); got != want {
			t.Errorf("guestAbsClean(%q) = %v", p, got)
		}
	}
}
