//go:build unix

package sandbox

import (
	"os"
	"testing"

	"github.com/itbm-labs/sandpit/internal/backend"
)

func TestAgentIdentity(t *testing.T) {
	ws := t.TempDir()
	direct := &Sandbox{Mode: ModeDirect, Mounts: []backend.Mount{{Source: ws, Destination: ws}}}
	mountless := &Sandbox{Mode: ModeMountless}

	// A daemon that runs as a user gives the agent the UID of that user.
	m := &manager{uid: 1234, gid: 5678}
	if u, h, uid, gid := m.agentIdentity(direct); u != "agent" || h != "/home/agent" || uid != 1234 || gid != 5678 {
		t.Fatalf("user daemon: %s %s %d %d", u, h, uid, gid)
	}

	// A root daemon gives the agent the owner of the workspace.
	m = &manager{uid: 0, gid: 0}
	if u, _, uid, _ := m.agentIdentity(mountless); u != "agent" || uid != 0 {
		t.Fatalf("root daemon, mountless: %s %d", u, uid)
	}
	if os.Getuid() != 0 {
		t.Skip("the rest needs root to change the owner of a folder")
	}
	if u, h, uid, gid := m.agentIdentity(direct); u != "root" || h != "/root" || uid != 0 || gid != 0 {
		t.Fatalf("root-owned workspace: %s %s %d %d", u, h, uid, gid)
	}
	if err := os.Chown(ws, 4321, 8765); err != nil {
		t.Fatal(err)
	}
	if u, h, uid, gid := m.agentIdentity(direct); u != "agent" || h != "/home/agent" || uid != 4321 || gid != 8765 {
		t.Fatalf("user-owned workspace: %s %s %d %d", u, h, uid, gid)
	}
}
