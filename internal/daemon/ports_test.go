package daemon

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"testing"

	"github.com/itbm-labs/sandpit/internal/gateway"
	"github.com/itbm-labs/sandpit/internal/portfwd"
	"github.com/itbm-labs/sandpit/internal/sandbox"
)

// TestPortRegistryShared checks that the gateway and the sandbox manager
// get the same registry of published ports. The gateway then refuses a
// guest connection to each host address that the manager reserves. The
// registry refuses the addresses of the listeners of the daemon, because the
// sandboxes open their ports first.
func TestPortRegistryShared(t *testing.T) {
	useFileSecrets(t)
	p := testPaths(t)
	var gwPorts gateway.PortLookup
	var mgrPorts *portfwd.Registry
	oldGW, oldMgr := newGateway, newManager
	newGateway = func(o gateway.Options) (*gateway.Gateway, error) {
		gwPorts = o.PublishedPorts
		return oldGW(o)
	}
	newManager = func(ctx context.Context, o sandbox.Options) (*sandbox.Manager, error) {
		mgrPorts = o.PortRegistry
		return oldMgr(ctx, o)
	}
	t.Cleanup(func() { newGateway, newManager = oldGW, oldMgr })
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	listen := ln.Addr().(*net.TCPAddr).AddrPort()
	ln.Close()
	if err := os.MkdirAll(p.ConfigDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.SettingsFile(), []byte("remote:\n  http:\n    listen: "+listen.String()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stop := startDaemon(t, p)
	defer stop()

	if mgrPorts == nil {
		t.Fatal("the manager has no port registry")
	}
	reg, ok := gwPorts.(*portfwd.Registry)
	if !ok || reg != mgrPorts {
		t.Fatalf("gateway port lookup %T %p, manager registry %p", gwPorts, reg, mgrPorts)
	}
	if _, _, err := mgrPorts.Reserve(portfwd.Owner{ID: "0123456789ab", Name: "box"},
		portfwd.Mapping{HostPort: 18080, GuestPort: 3000}); err != nil {
		t.Fatal(err)
	}
	if name, ok := gwPorts.Lookup(netip.MustParseAddr("127.0.0.1"), 18080); !ok || name != "box" {
		t.Fatalf("lookup = %q, %v", name, ok)
	}
	_, _, err = mgrPorts.Reserve(portfwd.Owner{ID: "0123456789ab", Name: "box"},
		portfwd.Mapping{HostIP: listen.Addr(), HostPort: listen.Port(), GuestPort: 3000})
	if !errors.Is(err, portfwd.ErrConflict) {
		t.Errorf("a sandbox got the address of the HTTP listener: %v", err)
	}
}
