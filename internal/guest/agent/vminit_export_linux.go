package agent

import "errors"

// The export VM.
//
// The daemon boots an export VM with a guestproto.BootConfig of mode
// guestproto.BootModeExport. The VM has one disk, the read-write disk of a
// stopped sandbox, and no shares and no network card. Stage 0 of an export
// VM mounts the disk read-only and does not change the root. sandpit-init
// then serves only guestproto.OpLayerExport (layerexport.go).

// exportTarget is the disk of an export VM. With an export target,
// sandpit-init reads no config, runs no boot steps and serves only hello,
// health, shutdown and guestproto.OpLayerExport.
type exportTarget struct {
	// dir is the root folder of the read-only file system of the disk.
	dir string
}

// stageExport is stage 0 of an export VM. disk is the device name of the
// read-write disk of the sandbox. This guest agent cannot boot an export
// VM, so stageExport returns an error, and the VM powers off.
func (s *vmBoot) stageExport(disk string) (*exportTarget, error) {
	return nil, errors.New("this guest agent cannot boot an export VM")
}
