//go:build e2e

package e2e

import (
	"errors"
	"net/http"
	"runtime"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// TestOpenVMMNeedsWindows checks that a daemon that does not run on
// Windows refuses the openvmm backend with a clear error: in the CLI (exit
// code 125) and in the API (HTTP status 503 and the code unavailable). The
// error does not say that the backend is not available in this version of
// Sandpit, and the daemon makes no sandbox.
func TestOpenVMMNeedsWindows(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the openvmm backend works on Windows")
	}
	d := Shared(t)
	ws := NewWorkspace(t)
	name := UniqueName("ov")
	const want = "the openvmm backend needs Windows"
	r := d.Run(t, "create", "shell", ws, "--template", Template(), "--backend", "openvmm", "--name", name)
	if r.Code != 125 || !strings.Contains(r.Stderr, want) || strings.Contains(r.Stderr, notInThisVersion) {
		t.Errorf("want exit code 125 and %q, and not %q: %s", want, notInThisVersion, r)
	}
	be := "openvmm"
	err := createRefused(t, d, api.SandboxCreate{Agent: "shell", Workspace: &ws, Backend: &be})
	var ae *client.Error
	if !errors.As(err, &ae) || ae.Status != http.StatusServiceUnavailable || ae.Code != client.CodeUnavailable || ae.Message != want {
		t.Fatalf("want HTTP status 503, the code unavailable and %q; got %#v", want, err)
	}
	if runtime.GOOS == "linux" && !strings.Contains(ae.Hint, "On Linux") {
		t.Errorf("the hint does not name the backends of Linux: %q", ae.Hint)
	}
	checkNoSandbox(t, d, name)
}
