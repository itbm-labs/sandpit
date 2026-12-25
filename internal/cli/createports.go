package cli

import (
	"context"
	"fmt"

	"github.com/spf13/pflag"

	"github.com/itbm-labs/sandpit/internal/portfwd"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// This file has the option --publish of run and create. It has the same
// port specs as port publish (parsePortSpec).

// registerPublish adds the option --publish to fs.
func registerPublish(fs *pflag.FlagSet, dst *[]string) {
	fs.StringArrayVarP(dst, "publish", "p", nil, "publish a guest port on the host: "+publishSpecForm+", for example 3000 or 8080:3000 (repeatable; see sandpit port publish)")
}

// createPorts returns the ports of a create request from the values of
// --publish. It returns nil when there are none.
func createPorts(specs []string) (*[]api.Port, error) {
	if len(specs) == 0 {
		return nil, nil
	}
	names, ports, err := parsePorts(specs, parsePortSpec)
	if err != nil {
		return nil, err
	}
	if len(names) > portfwd.MaxMappings {
		return nil, &sandpitError{msg: fmt.Sprintf("--publish gives %d ports, more than %d", len(names), portfwd.MaxMappings),
			hint: "A sandbox can have at most " + fmt.Sprint(portfwd.MaxMappings) + " published ports."}
	}
	out := make([]api.Port, 0, len(names))
	for _, n := range names {
		out = append(out, ports[n].apiPort())
	}
	return &out, nil
}

// showPublished tells the host address of each published port of a sandbox
// after run or create with --publish, and warns about an address that other
// computers can connect to.
func (a *app) showPublished(c *client.Client, name string, ports []api.Port) {
	ports = append([]api.Port(nil), ports...)
	sortPorts(ports)
	for _, p := range ports {
		if portState(p) == string(api.PortStateFailed) {
			// The user has the warning of the start already.
			continue
		}
		a.infof("Published %s", clean(portString(p)))
		a.warnExposed(p)
	}
	if len(ports) > 0 && c.Remote() {
		a.remotePortNote(name, ports[0].GuestPort)
	}
}

// remotePortNote tells where a published port of a remote host opens, and how
// to open the guest port of the sandbox name on this computer.
func (a *app) remotePortNote(name string, guestPort int) {
	a.infof("The daemon is on a remote host, so the port opens on the server, not on this computer. To open a port on this computer, run: %s",
		a.sandpitCmd(fmt.Sprintf("port forward %s %d", clean(name), guestPort)))
}

// publishMissing publishes the ports of --publish of a sandbox that exists.
// The daemon gives the same port again for a port that the sandbox has. sb
// runs, so the daemon opens each host port at once, and an error stops run
// before it attaches.
func (a *app) publishMissing(ctx context.Context, c *client.Client, sb *api.Sandbox, ports []api.Port) error {
	var out []api.Port
	for _, p := range ports {
		got, err := c.PublishPort(ctx, sb.Name, p)
		if err != nil {
			return a.freePortErr(err, p.HostPort, p.GuestPort)
		}
		out = append(out, *got)
	}
	a.showPublished(c, sb.Name, out)
	return nil
}

// sandboxPorts returns the published ports of sb.
func sandboxPorts(sb *api.Sandbox) []api.Port {
	if sb.Ports == nil {
		return nil
	}
	return *sb.Ports
}
