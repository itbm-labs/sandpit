package cli

import (
	"errors"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/backend/gvisor/runscpath"
)

// noRunsc removes runsc from the fake host.
func noRunsc(p *probes, host *fakeHost) {
	delete(host.stats, "/usr/bin/runsc")
	look := p.lookPath
	p.lookPath = func(n string) (string, error) {
		if n == "runsc" {
			return "", exec.ErrNotFound
		}
		return look(n)
	}
}

// TestDoctorNoRunsc checks that doctor names the gVisor release and the exact
// commands, for a build from source and for a release.
func TestDoctorNoRunsc(t *testing.T) {
	const tested = "Hint: Install gVisor " + runscpath.TestedRelease + ", the release that Sandpit is tested with, or give the path of runsc: " + setRunscPath + ". "
	doctor := func(set func(*probes, *fakeHost)) string {
		h := newHarness(t)
		noSocket(t, h)
		host := newFakeHost(t)
		delete(host.stats, "/dev/kvm")
		h.probes = host.probes(t)
		h.probes.goarch = "arm64"
		noRunsc(h.probes, host)
		if set != nil {
			set(h.probes, host)
		}
		h.mustRun(1, "doctor")
		return h.out()
	}
	has(t, doctor(nil), "fail  runsc            gVisor (runsc) is not in PATH", tested+"In the source folder of Sandpit, run: "+
		"scripts/fetch-runsc.sh -a arm64 bin/gvisor && sudo mkdir -p /usr/lib/sandpit && "+
		"sudo cp -r bin/gvisor/arm64/runsc bin/gvisor/arm64/gvisor-bin /usr/lib/sandpit\n")
	if runtime.GOOS != "windows" {
		has(t, doctor(func(p *probes, host *fakeHost) {
			host.stats["/src/sandpit/bin/sandpitd"], host.stats["/src/sandpit/scripts/fetch-runsc.sh"] = true, true
			p.executable = func() (string, error) { return "/src/sandpit/bin/sandpit", nil }
		}), tested+"Run: /src/sandpit/scripts/fetch-runsc.sh -a arm64 /src/sandpit/bin/gvisor && mkdir -p /src/sandpit/bin/lib/sandpit && "+
			"cp -r /src/sandpit/bin/gvisor/arm64/runsc /src/sandpit/bin/gvisor/arm64/gvisor-bin /src/sandpit/bin/lib/sandpit\n")
	}
	setVersion(t, "1.2.3")
	has(t, doctor(nil), tested+"The packages and the tarball of Sandpit have it, so install Sandpit again.\n")
}

// TestDoctorRunscDoesNotRun checks that doctor fails the runsc check when
// "runsc --version" fails or writes nothing, as the gVisor backend does.
func TestDoctorRunscDoesNotRun(t *testing.T) {
	for _, tc := range []struct {
		name, out string
		err       error
		want      string
	}{
		{"fails", "/usr/bin/runsc: cannot execute binary file\n", errors.New("exit status 126"),
			"fail  runsc            runsc at /usr/bin/runsc does not run: exit status 126: /usr/bin/runsc: cannot execute binary file"},
		{"no output", "", nil, "fail  runsc            runsc at /usr/bin/runsc does not run: no version output"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			noSocket(t, h)
			host := newFakeHost(t)
			// With no KVM, new sandboxes need gVisor.
			delete(host.stats, "/dev/kvm")
			p := host.probes(t)
			run := p.run
			p.run = func(name string, args ...string) (string, error) {
				if filepath.Base(name) == "runsc" {
					return tc.out, tc.err
				}
				return run(name, args...)
			}
			h.probes = p
			if code := h.run("doctor"); code != 1 {
				t.Errorf("exit %d", code)
			}
			if !strings.Contains(h.out(), tc.want) || !strings.Contains(h.out(), "Hint: Install the complete gVisor release again") {
				t.Errorf("doctor output has no %q:\n%s", tc.want, h.out())
			}
		})
	}
}
