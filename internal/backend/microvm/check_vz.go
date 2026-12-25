//go:build linux || darwin || windows

package microvm

import (
	"bytes"
	"debug/elf"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

// The checks of the vz and openvmm backends that do not need macOS or
// Windows. Check of macOS (check_darwin.go) and of Windows
// (check_windows.go) use them; the tests run on Linux too.

const (
	// arm64ImageMagic is the magic number of an arm64 Linux kernel image,
	// at arm64ImageMagicOffset (see Documentation/arch/arm64/booting.rst).
	arm64ImageMagic       = "ARM\x64"
	arm64ImageMagicOffset = 56

	// An x86-64 bzImage has the boot flag 0xaa55 at bootFlagOffset and the
	// magic number bzHeaderMagic at bzHeaderMagicOffset (see
	// Documentation/arch/x86/boot.rst).
	bootFlagOffset      = 0x1fe
	bzHeaderMagic       = "HdrS"
	bzHeaderMagicOffset = 0x202
)

// VZKernelName returns the file name of the guest kernel of the vz backend
// for the architecture arch (a Go name). Virtualization.framework boots an
// uncompressed kernel image on Apple silicon and a bzImage on an Intel Mac.
func VZKernelName(arch string) string {
	if arch == "amd64" {
		return "bzImage"
	}
	return "Image"
}

// parseVZProbe reads the output of "sandpit-vmm vz --probe": one JSON
// object. The error does not quote the output. A JSON null is not a
// result: it would decode to a result with no errors.
func parseVZProbe(out []byte) (vmmconf.VZProbeResult, error) {
	var r vmmconf.VZProbeResult
	if err := decodeProbe(out, &r); err != nil {
		return vmmconf.VZProbeResult{}, err
	}
	return r, nil
}

// parseOpenVMMProbe reads the output of "sandpit-vmm openvmm --probe": one
// JSON object. The output comes from a jailed process, so the rules of
// parseVZProbe apply. The caller cleans each text of the result before it
// shows it.
func parseOpenVMMProbe(out []byte) (vmmconf.OpenVMMProbeResult, error) {
	var r vmmconf.OpenVMMProbeResult
	if err := decodeProbe(out, &r); err != nil {
		return vmmconf.OpenVMMProbeResult{}, err
	}
	return r, nil
}

// decodeProbe decodes the output of a probe into r: at most
// maxProbeOutput bytes with one JSON object and nothing after it. The
// error does not quote the output.
func decodeProbe(out []byte, r any) error {
	if len(out) > maxProbeOutput {
		return fmt.Errorf("the helper test gave %d bytes of output; the limit is %d", len(out), maxProbeOutput)
	}
	out = bytes.TrimSpace(out)
	if len(out) == 0 || out[0] != '{' {
		return errors.New("the helper test gave output that is not a JSON result")
	}
	dec := json.NewDecoder(bytes.NewReader(out))
	if err := dec.Decode(r); err != nil {
		return errors.New("the helper test gave output that is not a JSON result")
	}
	if dec.More() {
		return errors.New("the helper test gave more than one JSON result")
	}
	return nil
}

// openVMMProbeProblems adds the problems of an OpenVMM probe result to k,
// and the version of openvmm.exe as a detail. Each text of the result is
// cleaned.
func openVMMProbeProblems(k *checker, r vmmconf.OpenVMMProbeResult) {
	if v := cleanText(r.Version, 64); v != "" {
		k.detail("openvmm_version", v)
	}
	if r.OK() {
		k.detail("probe", "ok")
		return
	}
	reason := func(s string) string {
		if c := cleanText(s, maxGuestText); c != "" {
			return c
		}
		return "no reason given"
	}
	if r.WHP != "" {
		k.problem("the Windows Hypervisor Platform does not work: %s; turn on the Windows feature "+
			"Windows Hypervisor Platform and restart Windows, or in a virtual machine, turn on nested virtualisation",
			reason(r.WHP))
	}
	if r.OpenVMM != "" {
		k.problem("openvmm.exe does not work: %s; install the complete Sandpit release, or set microvm.openvmm_path",
			reason(r.OpenVMM))
	}
	if r.Boot != "" {
		k.problem("OpenVMM cannot boot a test VM: %s", reason(r.Boot))
	}
	if r.Jail != "" {
		k.problem("the jail of the helper does not work: %s", reason(r.Jail))
	}
}

// guestMachines are the ELF machines of the guest architectures, by their
// Go names.
var guestMachines = map[string]elf.Machine{"amd64": elf.EM_X86_64, "arm64": elf.EM_AARCH64}

// checkGuestBinaryArch checks that the file p is a program for the guest:
// a 64-bit Linux ELF executable for the architecture arch (a Go name,
// amd64 or arm64).
func checkGuestBinaryArch(p, arch string) error {
	want, ok := guestMachines[arch]
	if !ok {
		return fmt.Errorf("the guest architecture %s is not supported", arch)
	}
	f, err := elf.Open(p)
	if err != nil {
		return errors.New("it is not a Linux program (ELF)")
	}
	defer f.Close()
	if f.Class != elf.ELFCLASS64 || f.Machine != want {
		return fmt.Errorf("it is a program for %s, not for linux/%s", f.Machine, arch)
	}
	if f.Type != elf.ET_EXEC && f.Type != elf.ET_DYN {
		return errors.New("it is not an executable program")
	}
	return nil
}

// checkKernelFor checks the header of the guest kernel at p for the
// architecture arch: on amd64, an uncompressed vmlinux (an ELF executable
// for x86-64); on arm64, an uncompressed kernel image. OpenVMM and
// Virtualization.framework cannot boot a compressed kernel.
func checkKernelFor(p, arch string) error {
	if arch == "arm64" {
		return checkKernelImage(p)
	}
	if arch != "amd64" {
		return fmt.Errorf("the guest architecture %s is not supported", arch)
	}
	f, err := elf.Open(p)
	if err != nil {
		return errors.New("the file is not an uncompressed x86-64 Linux kernel (vmlinux)")
	}
	defer f.Close()
	if f.Class != elf.ELFCLASS64 || f.Machine != elf.EM_X86_64 || f.Type != elf.ET_EXEC {
		return fmt.Errorf("the file is an ELF file for %s, not an x86-64 Linux kernel (vmlinux)", f.Machine)
	}
	return nil
}

// checkVZKernel checks the header of the guest kernel of the vz backend at
// p for the architecture arch: an uncompressed kernel image on arm64, and a
// bzImage on amd64.
func checkVZKernel(p, arch string) error {
	switch arch {
	case "arm64":
		return checkKernelImage(p)
	case "amd64":
		return checkBzImage(p)
	}
	return fmt.Errorf("the guest architecture %s is not supported", arch)
}

// checkBzImage checks the header of the guest kernel at p: an x86-64
// bzImage.
func checkBzImage(p string) error {
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()
	hdr := make([]byte, bzHeaderMagicOffset+len(bzHeaderMagic))
	if _, err := io.ReadFull(f, hdr); err != nil {
		return errors.New("the file is too short for a kernel image")
	}
	if hdr[bootFlagOffset] != 0x55 || hdr[bootFlagOffset+1] != 0xaa || string(hdr[bzHeaderMagicOffset:]) != bzHeaderMagic {
		return errors.New("the file is not an x86-64 Linux kernel in the bzImage format")
	}
	return nil
}

// checkKernelImage checks the header of the guest kernel at p: an
// uncompressed arm64 Linux kernel image. Virtualization.framework cannot
// boot a compressed kernel.
func checkKernelImage(p string) error {
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()
	hdr := make([]byte, arm64ImageMagicOffset+len(arm64ImageMagic))
	if _, err := io.ReadFull(f, hdr); err != nil {
		return errors.New("the file is too short for a kernel image")
	}
	if string(hdr[arm64ImageMagicOffset:]) != arm64ImageMagic {
		return errors.New("the file is not an uncompressed arm64 Linux kernel image")
	}
	return nil
}
