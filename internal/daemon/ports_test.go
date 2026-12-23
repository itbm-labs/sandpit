package daemon

import (
	"context"
	"net/netip"
	"testing"

	"github.com/itbm-labs/sandpit/internal/gateway"
	"github.com/itbm-labs/sandpit/internal/portfwd"
	"github.com/itbm-labs/sandpit/internal/sandbox"
)

// TestPortRegistryShared checks that the gateway and the sandbox manager
// get the same registry of published ports. The gateway then refuses a
// guest connection to each host address that the manager reserves.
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
}
