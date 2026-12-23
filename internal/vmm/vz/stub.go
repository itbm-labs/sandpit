//go:build !darwin || !cgo

package vz

import (
	"errors"
	"io"
	"log/slog"
	"runtime"

	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

// errUnsupported tells why this build has no vz helper.
var errUnsupported = func() error {
	if runtime.GOOS == "darwin" {
		return errors.New("this sandpit-vmm was built without cgo; the vz helper needs a build with CGO_ENABLED=1")
	}
	return errors.New("the vz helper needs macOS")
}()

func platformRun(_ *vmmconf.Config, log *slog.Logger, _ io.Writer, _ runOptions) int {
	log.Error("cannot start the helper", "err", errUnsupported)
	return 1
}

func platformProbe(string, string) (vmmconf.VZProbeResult, error) {
	return vmmconf.VZProbeResult{}, errUnsupported
}
