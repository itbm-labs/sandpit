//go:build !windows

package cli

import (
	"slices"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// TestCompletionOfSavedHosts checks the saved hosts as arguments.
func TestCompletionOfSavedHosts(t *testing.T) {
	rh := newRemoteHarness(t, "cli")
	rh.mustRun(0, "host", "add", "build", rh.fake.sshURL())
	h := rh.harness
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude"})
	for _, c := range []struct {
		args []string
		want []string
	}{
		{[]string{"host", "rm", ""}, []string{"build"}},
		{[]string{"host", "rm", "build", ""}, nil},
		{[]string{"host", "use", ""}, []string{"local", "build"}},
		{[]string{"move", ""}, []string{"box"}},
		{[]string{"move", "box", ""}, []string{"local", "build"}},
		{[]string{"move", "box", "build", ""}, nil},
	} {
		if got, dir := h.complete(c.args...); !slices.Equal(got, c.want) || dir != ":4" {
			t.Errorf("complete %q = %q, %s, want %q", c.args, got, dir, c.want)
		}
	}
}
