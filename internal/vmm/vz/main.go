package vz

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"

	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

// Usage is the usage text of "sandpit-vmm vz".
const Usage = `usage: sandpit-vmm vz --config <vmm.json>
       sandpit-vmm vz --probe --dir <dir> --kernel <file>
`

// Main runs "sandpit-vmm vz" with the arguments after "vz", and returns
// the exit code:
//
//   - --config runs the helper of one microVM. With
//     vmmconf.EnvExitWithParent=1 in the environment, the helper stops
//     the VM when the daemon ends (a builder VM).
//   - --probe checks Virtualization.framework, validates a test VM with
//     the kernel, and applies the Seatbelt profile to itself. dir is an
//     empty folder for the test files. The probe prints one
//     vmmconf.VZProbeResult.
func Main(args []string) int {
	fs := flag.NewFlagSet("vz", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	cfgPath := fs.String("config", "", "the vmm.json file")
	probe := fs.Bool("probe", false, "check the host and print the result")
	dir := fs.String("dir", "", "an empty folder for the test files of the probe")
	kernel := fs.String("kernel", "", "the guest kernel for the test VM of the probe")
	if err := fs.Parse(args); err != nil {
		fmt.Fprintf(os.Stderr, "sandpit-vmm vz: %v\n%s", err, Usage)
		return 2
	}
	switch {
	case fs.NArg() != 0:
	case *probe && *cfgPath == "" && *dir != "" && *kernel != "":
		return runProbe(*dir, *kernel)
	case !*probe && *cfgPath != "" && *dir == "" && *kernel == "":
		return runHelper(*cfgPath, runOptions{exitWithParent: os.Getenv(vmmconf.EnvExitWithParent) == "1"})
	}
	fmt.Fprint(os.Stderr, Usage)
	return 2
}

// runOptions are the options of a run of the helper.
type runOptions struct {
	// exitWithParent stops the VM and ends the helper when the parent
	// process (the daemon) ends (vmmconf.EnvExitWithParent). The driver
	// sets it for a builder VM. macOS has no parent death signal, so the
	// helper checks its parent process ID.
	exitWithParent bool
}

// runHelper runs the helper of the microVM of vmm.json at cfgPath.
func runHelper(cfgPath string, opts runOptions) int {
	out := newCappedLog(os.Stderr, maxLogBytes)
	log := slog.New(slog.NewTextHandler(out, nil))
	cfg, err := vmmconf.Load(cfgPath)
	if err != nil {
		log.Error("cannot read the configuration", "err", err)
		return 1
	}
	if cfg.Kind != vmmconf.KindVZ {
		log.Error("the configuration is not for a vz helper", "kind", cfg.Kind)
		return 1
	}
	log = log.With("sandbox", cfg.SandboxID)
	return platformRun(cfg, log, out, opts)
}

// runProbe runs the probe and prints its result.
func runProbe(dir, kernel string) int {
	r, err := platformProbe(dir, kernel)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sandpit-vmm vz:", err)
		return 1
	}
	if err := json.NewEncoder(os.Stdout).Encode(r); err != nil {
		fmt.Fprintln(os.Stderr, "sandpit-vmm vz:", err)
		return 1
	}
	return 0
}
