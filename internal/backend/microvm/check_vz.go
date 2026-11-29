//go:build linux || darwin

package microvm

import (
	"bytes"
	"debug/elf"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/itbm/sandpit/internal/vmm/vmmconf"
)

// The checks of the vz backend that do not need macOS. Check of macOS
// (check_darwin.go) uses them; the tests run on Linux too.

const (
	// arm64ImageMagic is the magic number of an arm64 Linux kernel image,
	// at arm64ImageMagicOffset (see Documentation/arch/arm64/booting.rst).
	arm64ImageMagic       = "ARM\x64"
	arm64ImageMagicOffset = 56
)

// parseVZProbe reads the output of "sandpit-vmm vz --probe": one JSON
// object. The error does not quote the output. A JSON null is not a
// result: it would decode to a result with no errors.
func parseVZProbe(out []byte) (vmmconf.VZProbeResult, error) {
	var r vmmconf.VZProbeResult
	if len(out) > maxProbeOutput {
		return r, fmt.Errorf("the helper test gave %d bytes of output; the limit is %d", len(out), maxProbeOutput)
	}
	out = bytes.TrimSpace(out)
	if len(out) == 0 || out[0] != '{' {
		return vmmconf.VZProbeResult{}, errors.New("the helper test gave output that is not a JSON result")
	}
	dec := json.NewDecoder(bytes.NewReader(out))
	if err := dec.Decode(&r); err != nil {
		return vmmconf.VZProbeResult{}, errors.New("the helper test gave output that is not a JSON result")
	}
	if dec.More() {
		return vmmconf.VZProbeResult{}, errors.New("the helper test gave more than one JSON result")
	}
	return r, nil
}

// checkGuestBinary checks that the file p is a program for the guest: a
// Linux ELF executable for arm64.
func checkGuestBinary(p string) error {
	f, err := elf.Open(p)
	if err != nil {
		return errors.New("it is not a Linux program (ELF)")
	}
	defer f.Close()
	if f.Class != elf.ELFCLASS64 || f.Machine != elf.EM_AARCH64 {
		return fmt.Errorf("it is a program for %s, not for linux/arm64", f.Machine)
	}
	if f.Type != elf.ET_EXEC && f.Type != elf.ET_DYN {
		return errors.New("it is not an executable program")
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
