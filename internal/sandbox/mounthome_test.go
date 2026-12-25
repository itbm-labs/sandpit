package sandbox

import (
	"slices"
	"testing"

	"github.com/itbm-labs/sandpit/internal/backend"
)

// TestMountHome checks a mount destination in the home folder of the sandbox:
// "~/" is the home folder of the user that runs the agent.
func TestMountHome(t *testing.T) {
	te := newTestEnv(t)
	src := t.TempDir()
	ws := workspaceDir(t, "x")
	_, home, _, _ := te.mi.agentIdentity(&Sandbox{Mode: ModeDirect, Mounts: []backend.Mount{{Source: ws}}})
	for _, tt := range []struct{ name, in, want string }{
		{"m-1", "~/data", home + "/data"},
		{"m-2", "~/.cache/npm/", home + "/.cache/npm"},
		{"m-3", "~/a/../../../b", home + "/b"},
		{"m-4", "/home/agent/abs", "/home/agent/abs"},
	} {
		sb := te.create(CreateRequest{Agent: "shell", Name: tt.name, Workspace: ws, Mounts: []backend.Mount{{Source: src, Destination: tt.in}}})
		if !slices.ContainsFunc(sb.Mounts, func(mt backend.Mount) bool { return mt.Destination == tt.want }) {
			t.Errorf("%s: the mounts are %+v, want one at %s", tt.in, sb.Mounts, tt.want)
		}
	}
	for _, in := range []string{"~", "~/", "~/..", "~user/x", "data"} {
		_, err := te.m.Create(bg, CreateRequest{Agent: "shell", Workspace: ws, Mounts: []backend.Mount{{Source: src, Destination: in}}})
		if e := asError(err, ""); e == nil || e.Code != CodeInvalid {
			t.Errorf("%s: %v", in, err)
		}
	}

	// The user of the host does not change the home folder on Windows, where a
	// daemon has no UID (hostIDs) and a folder has no owner with a UID.
	if hostOS == "windows" {
		if got := te.mi.guestHome(CreateRequest{Workspace: ws}, ModeDirect); got != agentHome {
			t.Errorf("a workspace on Windows: %s", got)
		}
		return
	}
	// A root daemon: the agent runs as root for a workspace of root, and as
	// the agent user with no workspace.
	te.mi.uid = 0
	if got := te.mi.guestHome(CreateRequest{}, ModeMountless); got != agentHome {
		t.Errorf("mountless: %s", got)
	}
	if got := te.mi.guestHome(CreateRequest{Workspace: "/"}, ModeDirect); got != "/root" {
		t.Errorf("a workspace of root: %s", got)
	}
	te.mi.uid = 1000
	if got := te.mi.guestHome(CreateRequest{Workspace: "/"}, ModeDirect); got != agentHome {
		t.Errorf("a daemon of a user: %s", got)
	}
}
