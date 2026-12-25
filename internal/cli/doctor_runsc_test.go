package cli

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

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
