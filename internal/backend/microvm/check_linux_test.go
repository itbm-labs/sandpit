package microvm

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

// stubKVM makes the KVM check of Check return err.
func stubKVM(t *testing.T, err error) {
	t.Helper()
	old := kvmCheck
	kvmCheck = func(string) error { return err }
	t.Cleanup(func() { kvmCheck = old })
}

// checkWithProbe runs Check with the fake probe, which prints out.
func checkWithProbe(t *testing.T, d *driver, out string) backend.Check {
	t.Helper()
	setMode(t, modeProbe, envFakeProbe+"="+out)
	return d.Check(context.Background())
}

func TestCheckOK(t *testing.T) {
	stubKVM(t, nil)
	d := testDriver(t)
	c := checkWithProbe(t, d, `{"landlock_abi":6}`+"\n")
	if !c.Available || c.Reason != "" || c.Name != "libkrun" {
		t.Fatalf("Check = %+v", c)
	}
	for key, want := range map[string]string{"probe": "ok", "landlock": "ABI 6", "kvm": kvmDevice} {
		if c.Details[key] != want {
			t.Errorf("detail %s = %q, want %q", key, c.Details[key], want)
		}
	}
	for _, key := range []string{"kernel", "mode", "sandpit_vmm", "sandpit_init", "mke2fs", "libkrun", "libkrunfw"} {
		if c.Details[key] == "" {
			t.Errorf("no detail %s: %+v", key, c.Details)
		}
	}
	if slices.Contains(c.Limited, "docker") || slices.Contains(c.Limited, "resource-limits") || slices.Contains(c.Limited, FeatureHelperJail) {
		t.Errorf("Limited = %q", c.Limited)
	}
	if root := os.Geteuid() == 0; root != slices.Contains(c.Limited, FeatureFileOwnership) {
		t.Errorf("Limited = %q for a daemon with root %v", c.Limited, root)
	}
	// The probe ran in a folder of the runtime folder, and removed it.
	entries, _ := os.ReadDir(d.opts.Paths.RuntimeDir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".krun-probe-") {
			t.Errorf("the probe folder %s stays", e.Name())
		}
	}
}

func TestCheckProbeProblems(t *testing.T) {
	stubKVM(t, nil)
	d := testDriver(t)
	c := checkWithProbe(t, d, `{"kvm":"no \u001b[2Jkvm","network":"it has eth0","libkrun":"dlopen failed","config":"krun_set_vm_config: -22","jail":"landlock: `+"\u202e"+`bad\u0007","landlock_abi":0}`)
	if c.Available {
		t.Fatalf("Check = %+v", c)
	}
	for _, want := range []string{
		"the helper cannot use KVM: no  [2Jkvm",
		"the network namespace of the helper is not empty: it has eth0",
		"the helper cannot load libkrun and libkrunfw: dlopen failed; install the libkrun files",
		"libkrun cannot configure a test VM: krun_set_vm_config: -22",
		"the helper cannot apply its seccomp and Landlock jail: landlock:  bad",
	} {
		if !strings.Contains(c.Reason, want) {
			t.Errorf("Reason = %q, want %q", c.Reason, want)
		}
	}
	for _, bad := range []string{"\x1b", "\x07", "\u202e"} {
		if strings.Contains(c.Reason, bad) {
			t.Errorf("Reason has the character %q: %q", bad, c.Reason)
		}
	}
	if !strings.HasPrefix(c.Details["landlock"], "not available") {
		t.Errorf("landlock detail = %q", c.Details["landlock"])
	}
}

// TestCheckKVMProblem checks that Check tells the KVM problem of the
// daemon once, and not again for the probe.
func TestCheckKVMProblem(t *testing.T) {
	stubKVM(t, errors.New("/dev/kvm does not exist"))
	d := testDriver(t)
	c := checkWithProbe(t, d, `{"kvm":"open /dev/kvm: no such file","landlock_abi":3}`)
	if c.Available || c.Reason != "/dev/kvm does not exist" {
		t.Errorf("Check = %+v", c)
	}
}

func TestCheckProbeFails(t *testing.T) {
	stubKVM(t, nil)
	d := testDriver(t)
	setMode(t, modeProbeFail)
	c := d.Check(context.Background())
	if c.Available || !strings.Contains(c.Reason, "the helper test failed: sandpit-vmm probe: exit status 1: probe failed  [31mbadly [0m") {
		t.Errorf("Check = %+v", c)
	}
	if strings.Contains(c.Reason, "\x1b") {
		t.Errorf("Reason has an escape character: %q", c.Reason)
	}
}

func TestCheckBadProbeOutput(t *testing.T) {
	stubKVM(t, nil)
	d := testDriver(t)
	c := checkWithProbe(t, d, "secret \x1b[2J text")
	if c.Available || !strings.Contains(c.Reason, "not a JSON result") || strings.Contains(c.Reason, "secret") {
		t.Errorf("Check = %+v", c)
	}
}

func TestCheckMissingFiles(t *testing.T) {
	stubKVM(t, nil)
	d := testDriver(t)
	if err := os.RemoveAll(d.opts.LibDir); err != nil {
		t.Fatal(err)
	}
	d.opts.VMMPath = filepath.Join(t.TempDir(), "sandpit-vmm")
	c := d.Check(context.Background())
	if c.Available {
		t.Fatalf("Check = %+v", c)
	}
	for _, want := range []string{"sandpit-vmm", "install the complete Sandpit release", "mke2fs", "libkrun is not installed", "microvm.libkrun_path"} {
		if !strings.Contains(c.Reason, want) {
			t.Errorf("Reason = %q, want %q", c.Reason, want)
		}
	}
	if c.Details["probe"] != "" {
		t.Errorf("Check ran the probe with no sandpit-vmm: %+v", c.Details)
	}
}

func TestCheckKVM(t *testing.T) {
	dir := t.TempDir()
	err := checkKVM(filepath.Join(dir, "kvm"))
	if err == nil || !strings.Contains(err.Error(), "does not exist, so this host cannot run microVMs") ||
		!strings.Contains(err.Error(), "load the kvm module") {
		t.Errorf("checkKVM of a missing device = %v", err)
	}
	f := filepath.Join(dir, "file")
	if err := os.WriteFile(f, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkKVM(f); err == nil || !strings.Contains(err.Error(), "is not a KVM device") {
		t.Errorf("checkKVM of a file = %v", err)
	}
}

func TestCheckLandlock(t *testing.T) {
	for _, tt := range []struct {
		abi      int
		rootless bool
		limited  bool
	}{
		{6, true, false},
		{0, true, true},
		{0, false, false},
	} {
		k := &checker{c: backend.Check{Details: map[string]string{}}}
		checkLandlock(k, tt.abi, tt.rootless)
		if got := slices.Contains(k.c.Limited, FeatureHelperJail); got != tt.limited {
			t.Errorf("checkLandlock(%d, %v): helper-jail %v, want %v", tt.abi, tt.rootless, got, tt.limited)
		}
		if k.c.Details["landlock"] == "" || len(k.problems) != 0 {
			t.Errorf("checkLandlock(%d, %v): %+v, problems %q", tt.abi, tt.rootless, k.c, k.problems)
		}
	}
}

func TestParseProbe(t *testing.T) {
	for _, tt := range []struct {
		in   string
		want vmmconf.KrunProbeResult
		err  string
	}{
		{`{"landlock_abi":5}`, vmmconf.KrunProbeResult{LandlockABI: 5}, ""},
		{"\n {\"jail\":\"x\",\"landlock_abi\":0}\n", vmmconf.KrunProbeResult{Jail: "x"}, ""},
		{`{"network":"x","landlock_abi":5}`, vmmconf.KrunProbeResult{Network: "x", LandlockABI: 5}, ""},
		{``, vmmconf.KrunProbeResult{}, "not a JSON result"},
		{`[1]`, vmmconf.KrunProbeResult{}, "not a JSON result"},
		{`null`, vmmconf.KrunProbeResult{}, "not a JSON result"},
		{" null\n", vmmconf.KrunProbeResult{}, "not a JSON result"},
		{`{"landlock_abi":1}{"landlock_abi":2}`, vmmconf.KrunProbeResult{}, "more than one"},
		{`{"landlock_abi":-1}`, vmmconf.KrunProbeResult{}, "bad Landlock ABI"},
		{`{"landlock_abi":5000}`, vmmconf.KrunProbeResult{}, "bad Landlock ABI"},
		{strings.Repeat(" ", maxProbeOutput+1), vmmconf.KrunProbeResult{}, "the limit is"},
	} {
		got, err := parseProbe([]byte(tt.in))
		if tt.err != "" {
			if err == nil || !strings.Contains(err.Error(), tt.err) {
				t.Errorf("parseProbe(%.40q) = %v, want %q", tt.in, err, tt.err)
			}
			continue
		}
		if err != nil || got != tt.want {
			t.Errorf("parseProbe(%q) = %+v, %v; want %+v", tt.in, got, err, tt.want)
		}
	}
}

func FuzzParseProbe(f *testing.F) {
	for _, s := range []string{`{"landlock_abi":5}`, `{"kvm":"x","network":"n","libkrun":"y","config":"z","jail":"w","landlock_abi":0}`, `{}{}`, `{"landlock_abi":-3}`, "\x00\xff", "null",
		"{\"kvm\":\"\xff\u202e\u0085\",\"landlock_abi\":1}"} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, out []byte) {
		r, err := parseProbe(out)
		if err != nil {
			if r != (vmmconf.KrunProbeResult{}) {
				t.Fatalf("parseProbe gave %+v with the error %v", r, err)
			}
			if !utf8.ValidString(err.Error()) || strings.ContainsAny(err.Error(), "\x00\x1b") {
				t.Fatalf("the error %q has bad text", err)
			}
			return
		}
		if r.LandlockABI < 0 || r.LandlockABI > 1000 || len(out) > maxProbeOutput {
			t.Fatalf("parseProbe took %+v from %d bytes", r, len(out))
		}
		// The problems of a result are safe to show.
		k := &checker{c: backend.Check{Details: map[string]string{}}}
		probeProblems(k, r, true)
		// The JSON decoder changes bad UTF-8 to U+FFFD, which is safe text.
		for _, p := range k.problems {
			if !utf8.ValidString(p) {
				t.Fatalf("the problem %q is not valid UTF-8", p)
			}
			for _, c := range p {
				if unicode.IsControl(c) || unicode.Is(unicode.Bidi_Control, c) || c == ' ' || c == ' ' {
					t.Fatalf("the problem %q has the character %q", p, c)
				}
			}
		}
	})
}
