package cli

import (
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// Doctor and system info tell about lost records of the policy log, and
// say nothing when no record is lost.
func TestDoctorNetworkLog(t *testing.T) {
	h := newHarness(t)
	h.probes = newFakeHost(t).probes(t)
	set := func(l *api.NetworkLogInfo) {
		h.srv.Lock()
		h.srv.Info.NetworkLog = l
		h.srv.Unlock()
	}
	for _, l := range []*api.NetworkLogInfo{nil, {}} {
		set(l)
		h.mustRun(0, "doctor")
		if strings.Contains(h.out(), "network log") {
			t.Errorf("doctor has a network log line:\n%s", h.out())
		}
		h.mustRun(0, "system", "info")
		if strings.Contains(h.out(), "Network log:") {
			t.Errorf("info has a network log line:\n%s", h.out())
		}
	}

	set(&api.NetworkLogInfo{Lost: 3, Failing: true, Error: ptr("no space left\x1b[31m on device")})
	h.mustRun(0, "doctor")
	for _, want := range []string{"warn  network log", "could not write 3 records", "no space left", "Records are lost until"} {
		if !strings.Contains(h.out(), want) {
			t.Errorf("doctor does not have %q:\n%s", want, h.out())
		}
	}
	if strings.Contains(h.out(), "\x1b") {
		t.Errorf("doctor prints a control character: %q", h.out())
	}
	h.mustRun(0, "system", "info")
	if !strings.Contains(h.out(), "Network log:       3 records lost") {
		t.Errorf("info does not tell about the lost records:\n%s", h.out())
	}

	set(&api.NetworkLogInfo{Lost: 1, Error: ptr("no space left on device")})
	h.mustRun(0, "doctor")
	if !strings.Contains(h.out(), "could not write 1 record of") || !strings.Contains(h.out(), "do not come back") {
		t.Errorf("doctor after the failure:\n%s", h.out())
	}
}
