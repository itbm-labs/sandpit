package sandbox

import (
	"testing"

	"github.com/google/go-containerregistry/pkg/authn"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/mirror"
)

// withMirror gives the manager a registry mirror in a test folder.
func withMirror(t *testing.T) envOpt {
	m, err := mirror.Open(mirror.Options{Dir: t.TempDir(), Keychain: authn.NewMultiKeychain()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Close() })
	return func(_ *testEnv, o *Options) { o.Mirror = m }
}

// TestMirrorStart checks the registry mirror of a start: the guest config
// names the mirror when the daemon has a mirror and mirror.enabled is on,
// and the gateway serves it only to such a start. A running sandbox keeps
// the choice of its start, also after a restart of the daemon.
func TestMirrorStart(t *testing.T) {
	te := newTestEnv(t, withMirror(t))
	sb := te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "app"), Start: true})
	if got := te.drv.spec(sb.ID).Guest.RegistryMirror; got != netconf.MirrorURL {
		t.Errorf("RegistryMirror = %q, want %q", got, netconf.MirrorURL)
	}
	if !sb.Mirror {
		t.Error("Sandbox.Mirror is false after a start with the mirror")
	}
	eventually(t, "helper session", func() bool { return te.gw.served(sb.ID) > 0 })
	if te.gw.sandbox(sb.ID).NoMirror {
		t.Error("the gateway sandbox has NoMirror after a start with the mirror")
	}

	// mirror.enabled off: the running sandbox keeps the mirror, also when
	// the sessions connect again after a restart of the daemon.
	te.setSettings(func(s *config.Settings) { off := false; s.Mirror.Enabled = &off })
	n := te.gw.served(sb.ID)
	te.reopen()
	eventually(t, "helper session after the restart", func() bool { return te.gw.served(sb.ID) > n })
	if te.gw.sandbox(sb.ID).NoMirror {
		t.Error("the restart of the daemon took the mirror away from a running sandbox")
	}
	if !te.get(sb.Name).Mirror {
		t.Error("Sandbox.Mirror is false after the restart")
	}

	// The next start reads mirror.enabled again.
	te.mustOp(te.m.Stop(bg, sb.Name, 0))
	te.mustOp(te.m.Start(bg, sb.Name))
	if got := te.drv.spec(sb.ID).Guest.RegistryMirror; got != "" {
		t.Errorf("mirror.enabled off: RegistryMirror = %q", got)
	}
	if te.get(sb.Name).Mirror {
		t.Error("mirror.enabled off: Sandbox.Mirror is true")
	}
	eventually(t, "gateway sandbox with NoMirror", func() bool {
		g := te.gw.sandbox(sb.ID)
		return g != nil && g.NoMirror
	})
}

// TestMirrorNone checks that a manager with no mirror gives no sandbox the
// mirror, also with mirror.enabled on.
func TestMirrorNone(t *testing.T) {
	te := newTestEnv(t)
	if !te.getSettings().MirrorEnabled() {
		t.Fatal("mirror.enabled is off in the default settings")
	}
	sb := te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "app"), Start: true})
	if got := te.drv.spec(sb.ID).Guest.RegistryMirror; got != "" {
		t.Errorf("RegistryMirror = %q with no mirror", got)
	}
	if sb.Mirror {
		t.Error("Sandbox.Mirror is true with no mirror")
	}
	eventually(t, "helper session", func() bool { return te.gw.served(sb.ID) > 0 })
	if !te.gw.sandbox(sb.ID).NoMirror {
		t.Error("the gateway sandbox has no NoMirror with no mirror")
	}
}
