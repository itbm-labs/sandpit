package cli

import (
	"cmp"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/portfwd"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// This file has the port commands: port publish, port ls and port rm. The
// daemon applies the rules of package portfwd. The CLI parses a port spec
// with portfwd.ParseSpec, so that a bad spec fails before the first API
// call.

// The forms of a port spec, for the help texts.
const (
	publishSpecForm = portfwd.SpecForm
	hostSpecForm    = portfwd.HostSpecForm
)

// portSpec is a port spec from the command line, in the normal form of
// portfwd.Mapping.Validate.
type portSpec struct {
	// hostIP is the host address. It is not valid when the spec has no
	// host address.
	hostIP netip.Addr
	// hostPort is 0 when the daemon selects a free host port. It is never
	// 0 in a host spec (port rm).
	hostPort uint16
	// guestPort can be 0 in a host spec (port rm): then rm does not check
	// the guest port.
	guestPort uint16
}

// spec returns p as a portfwd.Spec.
func (p portSpec) spec() portfwd.Spec {
	return portfwd.Spec{HostIP: p.hostIP, HostPort: p.hostPort, GuestPort: p.guestPort}
}

// host returns the host part of p: the port alone when p has no host
// address, else the address and the port, for example [::1]:8080.
func (p portSpec) host() string { return p.spec().Host() }

// String returns p in the form of port publish, for example
// 127.0.0.1:8080:3000/tcp. For a host spec, it returns the host part.
func (p portSpec) String() string { return p.spec().String() }

// apiPort returns the publish request of p. With no host address, the
// daemon uses 127.0.0.1. With the host port 0, it selects a free host port.
func (p portSpec) apiPort() api.Port {
	out := api.Port{HostPort: int(p.hostPort), GuestPort: int(p.guestPort), Protocol: ptr(api.PortProtocolTcp)}
	if p.hostIP.IsValid() {
		out.HostIp = ptr(p.hostIP.String())
	}
	return out
}

// matches tells if the published port pt is on the host port of p and, if
// p has a host address, on that address. This is the rule of port rm.
func (p portSpec) matches(pt api.Port) bool {
	if pt.HostPort != int(p.hostPort) {
		return false
	}
	return !p.hostIP.IsValid() || portHostIP(pt) == p.hostIP
}

// parsePortSpec parses a spec of port publish with portfwd.ParseSpec:
// [[HOST_IP:]HOST_PORT:]GUEST_PORT[/tcp]. A range gives more than one port.
// The error is a Sandpit error (exit code 125), as a bad command line is.
func parsePortSpec(s string) ([]portSpec, error) {
	return fromSpecs(portfwd.ParseSpec(s))
}

// parseHostSpec parses a spec of port rm with portfwd.ParseHostSpec:
// [HOST_IP:]HOST_PORT[:GUEST_PORT].
func parseHostSpec(s string) ([]portSpec, error) {
	return fromSpecs(portfwd.ParseHostSpec(s))
}

// fromSpecs converts the result of a portfwd spec parser. An error becomes
// a Sandpit error with the message and the hint of portfwd.
func fromSpecs(list []portfwd.Spec, err error) ([]portSpec, error) {
	if err != nil {
		var pe *portfwd.Error
		if errors.As(err, &pe) {
			return nil, &sandpitError{msg: pe.Message, hint: pe.Hint}
		}
		return nil, &sandpitError{msg: err.Error()}
	}
	out := make([]portSpec, 0, len(list))
	for _, p := range list {
		out = append(out, portSpec{hostIP: p.HostIP, hostPort: p.HostPort, guestPort: p.GuestPort})
	}
	return out, nil
}

// parsePorts parses all specs with parse, before the first API call. The
// result has one name for each port: the spec as given, or the port alone
// for a port of a range. A port that is given again has one name.
func parsePorts(specs []string, parse func(string) ([]portSpec, error)) (names []string, ports map[string]portSpec, err error) {
	ports = map[string]portSpec{}
	for _, s := range specs {
		list, err := parse(s)
		if err != nil {
			return nil, nil, err
		}
		for _, p := range list {
			name := s
			if len(list) > 1 {
				name = p.String()
			}
			if _, ok := ports[name]; !ok {
				names = append(names, name)
			}
			ports[name] = p
		}
	}
	return names, ports, nil
}

// portHostIP returns the host address of a published port. An empty
// address is the default, 127.0.0.1. An address that is not correct gives
// an address that is not valid.
func portHostIP(p api.Port) netip.Addr {
	s := str(p.HostIp)
	if s == "" {
		return portfwd.DefaultHostIP()
	}
	ip, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Addr{}
	}
	return ip.Unmap()
}

// portHost returns the host address and the port of a published port, for
// example 127.0.0.1:8080 or [::1]:8080.
func portHost(p api.Port) string {
	host := str(p.HostIp)
	if host == "" {
		host = portfwd.DefaultHostIP().String()
	}
	return net.JoinHostPort(host, strconv.Itoa(p.HostPort))
}

// portGuest returns the guest port and the protocol, for example 3000/tcp.
func portGuest(p api.Port) string {
	proto := portfwd.ProtocolTCP
	if p.Protocol != nil && *p.Protocol != "" {
		proto = string(*p.Protocol)
	}
	return fmt.Sprintf("%d/%s", p.GuestPort, proto)
}

// portString returns a published port in the form
// 127.0.0.1:8080 -> 3000/tcp.
func portString(p api.Port) string { return portHost(p) + " -> " + portGuest(p) }

// portState returns the live state of a published port, or "" when the
// daemon did not send it.
func portState(p api.Port) string {
	if p.State == nil {
		return ""
	}
	return string(*p.State)
}

// portStateText returns the state of a published port for port ls and
// inspect. An open port that the daemon published itself has the state
// autoPublished.
func portStateText(p api.Port) string {
	if s := portState(p); s != string(api.PortStateListening) || p.Auto == nil || !*p.Auto {
		return s
	}
	return autoPublished
}

// portDetail returns the row of a published port in inspect, for example
// 127.0.0.1:8080 -> 3000/tcp (listening).
func portDetail(p api.Port) string {
	s := portString(p)
	state := portStateText(p)
	if e := str(p.Error); e != "" {
		state += ": " + oneLine(e)
	}
	if state != "" {
		s += " (" + state + ")"
	}
	return s
}

// maxPortList is the number of ports of one sandbox in the table of ls.
const maxPortList = 3

// portList returns the published ports of sb for the table of ls, for
// example 127.0.0.1:8080->3000/tcp. After maxPortList ports, it gives only
// the number of the others.
func portList(sb *api.Sandbox) string {
	if sb.Ports == nil {
		return ""
	}
	ports := slices.Clone(*sb.Ports)
	sortPorts(ports)
	var out []string
	for i, p := range ports {
		if i == maxPortList {
			out = append(out, fmt.Sprintf("+%d", len(ports)-i))
			break
		}
		out = append(out, portHost(p)+"->"+portGuest(p))
	}
	return strings.Join(out, ", ")
}

// sortPorts sorts published ports by sandbox, host address, host port and
// guest port.
func sortPorts(ports []api.Port) {
	slices.SortStableFunc(ports, func(x, y api.Port) int {
		if c := strings.Compare(str(x.Sandbox), str(y.Sandbox)); c != 0 {
			return c
		}
		if c := portHostIP(x).Compare(portHostIP(y)); c != 0 {
			return c
		}
		if c := cmp.Compare(x.HostPort, y.HostPort); c != 0 {
			return c
		}
		return cmp.Compare(x.GuestPort, y.GuestPort)
	})
}

// portRows adds a Port row to t for each published port of sb, and for each
// port that a program listens on and that is not published (inspect).
func portRows(t *table, sb *api.Sandbox) {
	ports := slices.Clone(sandboxPorts(sb))
	sortPorts(ports)
	for _, p := range ports {
		t.row("Port:", portDetail(p))
	}
	for _, p := range unpublishedPorts(sb) {
		t.row("Port:", listeningText(p)+" ("+notPublished+")")
	}
}

// warnFailedPorts prints a warning for each published port of sb that the
// daemon could not open, for example after a start.
func (a *app) warnFailedPorts(sb *api.Sandbox) {
	if sb == nil || sb.Ports == nil {
		return
	}
	for _, p := range *sb.Ports {
		a.warnFailedPort(sb.Name, p)
	}
}

// warnFailedPort prints a warning when the daemon could not open the
// published port p of the sandbox name.
func (a *app) warnFailedPort(name string, p api.Port) {
	if p.State == nil || *p.State != api.PortStateFailed {
		return
	}
	msg := fmt.Sprintf("sandbox %s cannot open the published port %s", clean(name), clean(portString(p)))
	if e := str(p.Error); e != "" {
		msg += ": " + oneLine(e)
	}
	a.warnf("%s", msg)
}

// warnExposed prints a warning when a published port listens on an
// address that is not a loopback address.
func (a *app) warnExposed(p api.Port) {
	ip := portHostIP(p)
	if !ip.IsValid() || ip.IsLoopback() {
		return
	}
	if ip.IsUnspecified() {
		a.warnf("%s listens on all addresses of this host. Other computers can connect to the port.", clean(portHost(p)))
		return
	}
	a.warnf("%s is not a loopback address. Other computers can connect to the port.", clean(portHost(p)))
}

// completeFirstSandbox completes a sandbox name for the first argument
// only.
func (a *app) completeFirstSandbox(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	if len(args) > 0 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	return a.completeSandboxes(cmd, args, toComplete)
}

func (a *app) portCmd() *cobra.Command {
	cmd := groupCmd("port", "Publish and forward the ports of a sandbox")
	cmd.Aliases = []string{"ports"}
	cmd.Long = `Port publishes TCP ports of a sandbox on the host. A program on the host
connects to the host port. The daemon forwards the connection to the guest
port on the loopback address of the guest.

A published port listens on 127.0.0.1, unless you give another host address.
The daemon keeps the published ports of a sandbox. When the sandbox stops,
the daemon closes the host ports. When the sandbox starts, the daemon opens
them again.

"port forward" opens a port on this computer in place of the host of the
daemon, and only while the command runs.`
	cmd.AddCommand(a.portPublishCmd(), a.portForwardCmd(), a.portLsCmd(), a.portRmCmd())
	return cmd
}

func (a *app) portPublishCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "publish NAME " + publishSpecForm + "...",
		Short: "Publish guest ports on the host",
		Long: `Publish forwards a host port to a guest port of the sandbox NAME. The default
HOST_IP is 127.0.0.1, so only programs on this host can connect. Put an IPv6
address in brackets, for example [::1]:8080:3000. HOST_IP is an IP address,
or localhost for 127.0.0.1.

With GUEST_PORT alone, the daemon selects a free host port. It uses the
number of the guest port when that port is free. The sandbox keeps the host
port when it starts again. With a HOST_IP, give 0 as the host port, for
example 0.0.0.0:0:3000.

HOST_PORT and GUEST_PORT can be ranges with the same number of ports, for
example 8000-8010:3000-3010.

An address that is not a loopback address, for example 0.0.0.0, lets other
computers connect to the port. Publish then shows a warning.

When the sandbox runs, the daemon opens the host port at once. When the
sandbox is stopped, the daemon opens the host port at the next start. A host
port belongs to one sandbox only. Sandpit publishes TCP ports only.

Publish shows each port as HOST_IP:HOST_PORT -> GUEST_PORT/tcp. Use -q to
show only the host addresses.

On a remote host (--host), the port opens on the server, not on this
computer. The default HOST_IP 127.0.0.1 is then the loopback address of the
server. To open a port on this computer, use "sandpit port forward".`,
		Example: `  sandpit port publish claude-my-app 3000
  sandpit port publish claude-my-app 8080:3000
  sandpit port publish claude-my-app 5173:5173 [::1]:5173:5173
  sandpit port publish claude-my-app 0.0.0.0:8080:3000`,
		Args:              minArgs(2, "a sandbox NAME and one or more port specs, for example 3000 or 8080:3000"),
		ValidArgsFunction: a.completeFirstSandbox,
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			names, specs, err := parsePorts(args[1:], parsePortSpec)
			if err != nil {
				return err
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			out := []api.Port{}
			stopped := false
			err = a.each(names, func(s string) error {
				p, err := c.PublishPort(cmd.Context(), name, specs[s].apiPort())
				if err != nil {
					return a.freePortErr(err, int(specs[s].hostPort), int(specs[s].guestPort))
				}
				out = append(out, *p)
				switch {
				case a.jsonOut():
				case a.quiet:
					fmt.Fprintln(a.out, clean(portHost(*p)))
				default:
					fmt.Fprintln(a.out, clean(portString(*p)))
				}
				a.warnExposed(*p)
				a.warnFailedPort(name, *p)
				if portState(*p) == string(api.PortStateStopped) {
					stopped = true
				}
				return nil
			})
			if a.jsonOut() {
				if perr := a.printJSON(out); perr != nil {
					return perr
				}
			}
			if stopped {
				a.infof("Sandbox %s does not run. The daemon opens the host ports when the sandbox starts.", clean(name))
			}
			if len(out) > 0 && c.Remote() {
				a.remotePortNote(name, out[0].GuestPort)
			}
			return err
		},
	}
}

// freePortErr returns the error of a publish. A daemon of an earlier
// version refuses the host port 0, and its error does not name the cause.
func (a *app) freePortErr(err error, hostPort, guestPort int) error {
	var ae *client.Error
	if hostPort == 0 && errors.As(err, &ae) && ae.Code == client.CodeInvalid && strings.Contains(ae.Message, "host_port must be from 1") {
		return a.oldDaemon("select a free host port", fmt.Sprintf("give a host port, for example %d:%d", max(guestPort, 1024), guestPort))
	}
	return err
}

// withGuestPort returns the ports that forward to the guest port of p, for
// port rm with a guest port. ports are the published ports of the sandbox
// name on the host port of p, at least one.
func withGuestPort(name string, p portSpec, ports []api.Port) ([]api.Port, error) {
	var out []api.Port
	for _, pt := range ports {
		if pt.GuestPort == int(p.guestPort) {
			out = append(out, pt)
		}
	}
	if len(out) == 0 {
		return nil, &sandpitError{msg: fmt.Sprintf("the published port %s of sandbox %s does not forward to guest port %d", portString(ports[0]), name, p.guestPort),
			hint: "To remove the port, run: sandpit port rm " + name + " " + p.host()}
	}
	return out, nil
}

func (a *app) portLsCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "ls [NAME]",
		Aliases: []string{"list"},
		Short:   "List the published ports and the ports that programs listen on",
		Long: `Ls shows the published ports of the sandbox NAME. With no NAME, ls shows the
published ports of all sandboxes.

The state is listening when the host port is open, and stopped when the
sandbox does not run. The state is failed when the daemon cannot open the
host port. The error column then tells why.

Ls also shows the TCP ports that programs in a running sandbox listen on and
that are not published. They have no host address, and their state is
"listening, not published". To publish such a port, use sandpit port publish
NAME GUEST_PORT. When the setting ports.auto_publish is on, the daemon
publishes these ports itself, and their state is "listening,
auto-published". The program column shows the name that the sandbox gives.

Use -q to show only the host addresses of the published ports. The JSON
output also has only the published ports.`,
		Example: `  sandpit port ls claude-my-app
  sandpit port ls --format json`,
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) > 1 {
				return usagef(cmd, "%s takes at most one sandbox NAME", cmd.CommandPath())
			}
			return nil
		},
		ValidArgsFunction: a.completeFirstSandbox,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			ports := []api.Port{}
			var sbs []api.Sandbox
			if len(args) == 1 && (a.jsonOut() || a.quiet) {
				list, err := c.ListPorts(cmd.Context(), args[0])
				if err != nil {
					return err
				}
				sbs = []api.Sandbox{{Name: args[0], Ports: &list}}
			} else if len(args) == 1 {
				sb, err := c.GetSandbox(cmd.Context(), args[0])
				if err != nil {
					return err
				}
				sbs = []api.Sandbox{*sb}
			} else if sbs, err = c.ListSandboxes(cmd.Context(), nil); err != nil {
				return err
			}
			for _, sb := range sbs {
				for _, p := range sandboxPorts(&sb) {
					if str(p.Sandbox) == "" {
						p.Sandbox = ptr(sb.Name)
					}
					ports = append(ports, p)
				}
			}
			sortPorts(ports)
			switch {
			case a.jsonOut():
				return a.printJSON(ports)
			case a.quiet:
				for _, p := range ports {
					fmt.Fprintln(a.out, clean(portHost(p)))
				}
				return nil
			}
			return a.portTable(sbs, len(args) == 0)
		},
	}
}

// portTable prints the table of port ls: the published ports of the
// sandboxes sbs, and the ports that programs in them listen on and that are
// not published. all adds the column of the sandbox. The column of the
// programs is there only when a sandbox reports listening ports.
func (a *app) portTable(sbs []api.Sandbox, all bool) error {
	sbs = slices.Clone(sbs)
	slices.SortFunc(sbs, func(x, y api.Sandbox) int { return strings.Compare(x.Name, y.Name) })
	programs := slices.ContainsFunc(sbs, func(sb api.Sandbox) bool { return sb.ListeningPorts != nil && len(*sb.ListeningPorts) > 0 })
	headers := []string{"HOST", "GUEST", "STATE", "CONNECTIONS", "ERROR"}
	if programs {
		headers = slices.Insert(headers, 3, "PROGRAM")
	}
	if all {
		headers = slices.Insert(headers, 0, "SANDBOX")
	}
	t := newTable(a.out, headers...)
	row := func(sandbox, program string, cells ...string) {
		if programs {
			cells = slices.Insert(cells, 3, program)
		}
		if all {
			cells = slices.Insert(cells, 0, sandbox)
		}
		t.row(cells...)
	}
	for _, sb := range sbs {
		ports := slices.Clone(sandboxPorts(&sb))
		sortPorts(ports)
		for _, p := range ports {
			conns := ""
			if p.Connections != nil {
				conns = strconv.Itoa(*p.Connections)
			}
			row(sb.Name, listeningProgram(&sb, p.GuestPort), portHost(p), portGuest(p), portStateText(p), conns, oneLine(str(p.Error)))
		}
		for _, p := range unpublishedPorts(&sb) {
			row(sb.Name, oneLine(str(p.Process)), "", fmt.Sprintf("%d/%s", p.GuestPort, portfwd.ProtocolTCP), notPublished, "", "")
		}
	}
	return t.flush()
}

func (a *app) portRmCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "rm NAME " + hostSpecForm + "...",
		Aliases: []string{"remove"},
		Short:   "Remove published ports",
		Long: `Rm removes published ports of the sandbox NAME. The daemon closes the host
ports and their open connections. With only HOST_PORT, rm removes the port
on all host addresses. Give HOST_IP to remove the port on one host address,
for example 127.0.0.1:8080 or [::1]:8080.

The spec of port publish is also correct, for example 8080:3000. Rm then
removes the port only when it forwards to that guest port.

Rm shows each port that it removed. Use -q to show only the host addresses.`,
		Example: `  sandpit port rm claude-my-app 8080
  sandpit port rm claude-my-app [::1]:5173`,
		Args:              minArgs(2, "a sandbox NAME and one or more host ports, for example 8080"),
		ValidArgsFunction: a.completePublished,
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			names, specs, err := parsePorts(args[1:], parseHostSpec)
			if err != nil {
				return err
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			// The ports before the removal tell what each removal
			// removed. The DELETE call returns no body.
			before, err := c.ListPorts(cmd.Context(), name)
			if err != nil {
				return err
			}
			sortPorts(before)
			out := []api.Port{}
			err = a.each(names, func(s string) error {
				p := specs[s]
				var gone []api.Port
				for _, pt := range before {
					if p.matches(pt) {
						gone = append(gone, pt)
					}
				}
				var err error
				switch {
				case p.guestPort != 0 && len(gone) > 0:
					if gone, err = withGuestPort(name, p, gone); err != nil {
						return err
					}
					// A host port can have another guest port on another
					// host address, so remove each port with its address.
					for _, pt := range gone {
						if err = c.UnpublishPortAddr(cmd.Context(), name, portHostIP(pt).String(), pt.HostPort); err != nil {
							break
						}
					}
				case p.hostIP.IsValid():
					err = c.UnpublishPortAddr(cmd.Context(), name, p.hostIP.String(), int(p.hostPort))
				default:
					err = c.UnpublishPort(cmd.Context(), name, int(p.hostPort))
				}
				if err != nil {
					return err
				}
				out = append(out, gone...)
				switch {
				case a.jsonOut():
				case len(gone) == 0:
					fmt.Fprintln(a.out, clean(p.host()))
				case a.quiet:
					for _, pt := range gone {
						fmt.Fprintln(a.out, clean(portHost(pt)))
					}
				default:
					for _, pt := range gone {
						fmt.Fprintln(a.out, clean(portString(pt)))
					}
				}
				return nil
			})
			if a.jsonOut() {
				if perr := a.printJSON(out); perr != nil {
					return perr
				}
			}
			return err
		},
	}
}
