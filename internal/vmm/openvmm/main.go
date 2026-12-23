package openvmm

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"

	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

// Usage is the usage text of "sandpit-vmm openvmm".
const Usage = `usage: sandpit-vmm openvmm --config <vmm.json>
       sandpit-vmm openvmm --probe --dir <dir> --kernel <file> --openvmm <file>
`

// Main runs "sandpit-vmm openvmm" with the arguments after "openvmm", and
// returns the exit code:
//
//   - --config runs the helper of one microVM (see the package
//     documentation).
//   - --probe checks the Windows Hypervisor Platform and openvmm.exe,
//     boots a test VM with the kernel, and checks the jail of the probe
//     process. dir is an empty folder for the test files. The probe
//     prints one vmmconf.OpenVMMProbeResult.
func Main(args []string) int {
	fs := flag.NewFlagSet("openvmm", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	cfgPath := fs.String("config", "", "the vmm.json file")
	probe := fs.Bool("probe", false, "check the host and print the result")
	dir := fs.String("dir", "", "an empty folder for the test files of the probe")
	kernel := fs.String("kernel", "", "the guest kernel for the test VM of the probe")
	exe := fs.String("openvmm", "", "openvmm.exe for the test VM of the probe")
	if err := fs.Parse(args); err != nil {
		fmt.Fprintf(os.Stderr, "sandpit-vmm openvmm: %v\n%s", err, Usage)
		return 2
	}
	switch {
	case fs.NArg() != 0:
	case *probe && *cfgPath == "" && *dir != "" && *kernel != "" && *exe != "":
		return runProbe(newProber(), *dir, *kernel, *exe, os.Stdout)
	case !*probe && *cfgPath != "" && *dir == "" && *kernel == "" && *exe == "":
		return runHelper(*cfgPath, execStarter{})
	}
	fmt.Fprint(os.Stderr, Usage)
	return 2
}

// runHelper runs the helper of the microVM of vmm.json at cfgPath, and
// starts openvmm.exe with st.
func runHelper(cfgPath string, st starter) int {
	out := newCappedLog(os.Stderr, maxLogBytes)
	log := slog.New(slog.NewTextHandler(out, nil))
	// The job handle comes first: the helper must keep it in all cases,
	// and no child may get a copy.
	if err := takeJob(); err != nil {
		log.Error("cannot take the job of the helper", "err", err)
		return 1
	}
	cfg, err := vmmconf.Load(cfgPath)
	if err != nil {
		log.Error("cannot read the configuration", "err", err)
		return 1
	}
	if cfg.Kind != vmmconf.KindOpenVMM {
		log.Error("the configuration is not for an openvmm helper", "kind", cfg.Kind)
		return 1
	}
	log = log.With("sandbox", cfg.SandboxID)
	return newHelper(cfg, log, out, st).run()
}

// runProbe runs the probe and prints its result to w.
func runProbe(p prober, dir, kernel, exe string, w io.Writer) int {
	r := p.run(dir, kernel, exe)
	if err := json.NewEncoder(w).Encode(r); err != nil {
		fmt.Fprintln(os.Stderr, "sandpit-vmm openvmm:", err)
		return 1
	}
	return 0
}
