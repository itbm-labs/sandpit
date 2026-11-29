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

	"github.com/itbm/sandpit/internal/portfwd"
	"github.com/itbm/sandpit/pkg/api"
)

// This file has the port commands: port publish, port ls and port rm. The
// daemon applies the rules of package portfwd. The CLI uses the same rules
// for the address in a port spec, so that a bad spec fails before the
// first API call.

// maxPortSpec is the longest port spec that the CLI reads. The longest
// correct spec is shorter than 64 bytes.
const maxPortSpec = 128

// The forms and the examples of a port spec, for the hints.
const (
	publishSpecForm    = "[HOST_IP:]HOST_PORT:GUEST_PORT[/tcp]"
	publishSpecExample = "8080:3000"
	hostSpecForm       = "[HOST_IP:]HOST_PORT"
	hostSpecExample    = "8080"
)

// portSpec is a port spec from the command line, in the normal form of
// portfwd.Mapping.Validate.
type portSpec struct {
	// hostIP is the host address. It is not valid when the spec has no
	// host address.
	hostIP   netip.Addr
	hostPort uint16
	// guestPort is 0 in a host spec (port rm).
	guestPort uint16
}

// host returns the host part of p: the port alone when p has no host
// address, else the address and the port, for example [::1]:8080.
func (p portSpec) host() string {
	if !p.hostIP.IsValid() {
		return strconv.Itoa(int(p.hostPort))
	}
	return netip.AddrPortFrom(p.hostIP, p.hostPort).String()
}

// String returns p in the form of port publish, for example
// 127.0.0.1:8080:3000/tcp. For a host spec, it returns the host part.
func (p portSpec) String() string {
	if p.guestPort == 0 {
		return p.host()
	}
	return fmt.Sprintf("%s:%d/%s", p.host(), p.guestPort, portfwd.ProtocolTCP)
}

// apiPort returns the publish request of p. With no host address, the
// daemon uses 127.0.0.1.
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

// specParser parses one port spec and makes its errors.
type specParser struct {
	spec string
	// hostOnly is true for a spec of port rm.
	hostOnly bool
}

// example returns the example of the form of the spec, for the hints.
func (sp specParser) example() string {
	if sp.hostOnly {
		return hostSpecExample
	}
	return publishSpecExample
}

// fail returns the error for a bad spec. The error is a Sandpit error
// (exit code 125), as a bad command line is. An empty hint gives the hint
// with the form of the spec.
func (sp specParser) fail(hint, format string, args ...any) error {
	if hint == "" {
		form := publishSpecForm
		if sp.hostOnly {
			form = hostSpecForm
		}
		hint = "Use " + form + ", for example " + sp.example() + "."
	}
	spec := sp.spec
	if len(spec) > maxPortSpec {
		spec = spec[:maxPortSpec] + "..."
	}
	return &sandpitError{msg: fmt.Sprintf("bad port %q: %s", spec, fmt.Sprintf(format, args...)), hint: hint}
}

// parsePortSpec parses a spec of port publish:
// [HOST_IP:]HOST_PORT:GUEST_PORT[/tcp]. An IPv6 HOST_IP is in brackets,
// for example [::1]:8080:3000. HOST_IP must be an IP address, so localhost
// is not correct.
func parsePortSpec(s string) (portSpec, error) {
	sp := specParser{spec: s}
	if len(s) > maxPortSpec {
		return portSpec{}, sp.fail("", "the spec is longer than %d bytes", maxPortSpec)
	}
	body, proto, hasProto := strings.Cut(s, "/")
	switch {
	case hasProto && proto == "":
		return portSpec{}, sp.fail("Write /tcp, or leave out the protocol.", "the protocol after / is empty")
	case strings.ContainsRune(proto, ':'):
		return portSpec{}, sp.fail("", "the protocol must come last, after the guest port")
	}
	i := strings.LastIndexByte(body, ':')
	if i < 0 {
		return portSpec{}, sp.fail("", "give a host port and a guest port")
	}
	p, err := sp.parseHost(body[:i])
	if err != nil {
		return portSpec{}, err
	}
	if p.guestPort, err = sp.parsePort(body[i+1:], "guest port"); err != nil {
		return portSpec{}, err
	}
	return sp.validate(p, proto)
}

// parseHostSpec parses a spec of port rm: [HOST_IP:]HOST_PORT. An IPv6
// HOST_IP is in brackets, for example [::1]:8080.
func parseHostSpec(s string) (portSpec, error) {
	sp := specParser{spec: s, hostOnly: true}
	if len(s) > maxPortSpec {
		return portSpec{}, sp.fail("", "the spec is longer than %d bytes", maxPortSpec)
	}
	if q, err := parsePortSpec(s); err == nil {
		return portSpec{}, sp.fail("Use "+hostSpecForm+", for example "+q.host()+".", "give only the host part of the port, with no guest port")
	}
	if strings.Contains(s, "/") {
		return portSpec{}, sp.fail("", "give only the host part of the port, with no protocol")
	}
	p, err := sp.parseHost(s)
	if err != nil {
		return portSpec{}, err
	}
	return sp.validate(p, "")
}

// parseHost parses [HOST_IP:]HOST_PORT.
func (sp specParser) parseHost(s string) (portSpec, error) {
	var (
		p       portSpec
		ip      string
		port    string
		hasIP   bool
		bracket bool
	)
	switch {
	case strings.HasPrefix(s, "["):
		end := strings.IndexByte(s, ']')
		if end < 0 {
			return p, sp.fail("Put an IPv6 address in brackets, for example [::1]:"+sp.example()+".", "the IPv6 address has no closing bracket")
		}
		rest, ok := strings.CutPrefix(s[end+1:], ":")
		if !ok {
			return p, sp.fail("Give the host port after the address, for example [::1]:"+sp.example()+".", "no host port after the address")
		}
		ip, port, hasIP, bracket = s[1:end], rest, true, true
	case strings.Count(s, ":") == 0:
		port = s
	case strings.Count(s, ":") == 1:
		ip, port, _ = strings.Cut(s, ":")
		hasIP = true
	default:
		return p, sp.fail("Put an IPv6 address in brackets, for example [::1]:"+sp.example()+".", "an IPv6 address must be in brackets")
	}
	if hasIP {
		addr, err := sp.parseIP(ip, bracket)
		if err != nil {
			return p, err
		}
		p.hostIP = addr
	}
	var err error
	p.hostPort, err = sp.parsePort(port, "host port")
	return p, err
}

// parseIP parses the host address of a spec. bracket tells if the address
// was in brackets.
func (sp specParser) parseIP(s string, bracket bool) (netip.Addr, error) {
	switch {
	case s == "":
		return netip.Addr{}, sp.fail("Leave out HOST_IP to use 127.0.0.1, or give an IP address.", "the host address is empty")
	case strings.EqualFold(s, "localhost"):
		return netip.Addr{}, sp.fail("Use 127.0.0.1 or [::1], for example 127.0.0.1:"+sp.example()+".",
			"the host address must be an IP address, not localhost")
	}
	ip, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Addr{}, sp.fail("Use an IP address, for example 127.0.0.1 or [::1]. A host name is not correct.",
			"the host address %q is not an IP address", s)
	}
	if bracket != ip.Is6() {
		if bracket {
			return netip.Addr{}, sp.fail("Write an IPv4 address with no brackets, for example 127.0.0.1:"+sp.example()+".",
				"brackets are only for an IPv6 address")
		}
		return netip.Addr{}, sp.fail("Put an IPv6 address in brackets, for example [::1]:"+sp.example()+".", "an IPv6 address must be in brackets")
	}
	return ip, nil
}

// parsePort parses a port from 1 to 65535. what is "host port" or "guest
// port".
func (sp specParser) parsePort(s, what string) (uint16, error) {
	if s == "" {
		return 0, sp.fail("", "the %s is empty", what)
	}
	if len(s) > 5 || strings.Trim(s, "0123456789") != "" {
		return 0, sp.fail("", "the %s %q is not a number from 1 to 65535", what, s)
	}
	n, _ := strconv.Atoi(s)
	if n == 0 && what == "host port" {
		return 0, sp.fail("Give a host port from 1 to 65535. Sandpit does not select a free host port.", "host port 0 is not correct")
	}
	if n < 1 || n > 65535 {
		return 0, sp.fail("", "the %s %s is not from 1 to 65535", what, s)
	}
	return uint16(n), nil
}

// validate applies the rules of the daemon to p with portfwd, and returns
// p in their normal form. For example, an IPv4-mapped IPv6 address becomes
// the IPv4 address.
func (sp specParser) validate(p portSpec, proto string) (portSpec, error) {
	m := portfwd.Mapping{HostIP: p.hostIP, HostPort: p.hostPort, GuestPort: max(p.guestPort, 1), Protocol: proto}
	v, err := m.Validate()
	if err != nil {
		var pe *portfwd.Error
		if errors.As(err, &pe) {
			return portSpec{}, sp.fail(pe.Hint, "%s", pe.Message)
		}
		return portSpec{}, sp.fail("", "%v", err)
	}
	if p.hostIP.IsValid() {
		p.hostIP = v.HostIP
	}
	return p, nil
}

// parseSpecs parses all specs with parse, before the first API call.
func parseSpecs(specs []string, parse func(string) (portSpec, error)) ([]portSpec, error) {
	out := make([]portSpec, 0, len(specs))
	for _, s := range specs {
		p, err := parse(s)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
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

// portDetail returns the row of a published port in inspect, for example
// 127.0.0.1:8080 -> 3000/tcp (listening).
func portDetail(p api.Port) string {
	s := portString(p)
	state := portState(p)
	if e := str(p.Error); e != "" {
		state += ": " + oneLine(e)
	}
	if state != "" {
		s += " (" + state + ")"
	}
	return s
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

// portRows adds a Port row to t for each published port of sb (inspect).
func portRows(t *table, sb *api.Sandbox) {
	if sb.Ports == nil {
		return
	}
	ports := slices.Clone(*sb.Ports)
	sortPorts(ports)
	for _, p := range ports {
		t.row("Port:", portDetail(p))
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
	cmd := groupCmd("port", "Publish sandbox ports on the host")
	cmd.Long = `Port publishes TCP ports of a sandbox on the host. A program on the host
connects to the host port. The daemon forwards the connection to the guest
port on the loopback address of the guest.

A published port listens on 127.0.0.1, unless you give another host address.
The daemon keeps the published ports of a sandbox. When the sandbox stops,
the daemon closes the host ports. When the sandbox starts, the daemon opens
them again.`
	cmd.AddCommand(a.portPublishCmd(), a.portLsCmd(), a.portRmCmd())
	return cmd
}

func (a *app) portPublishCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "publish NAME " + publishSpecForm + "...",
		Short: "Publish guest ports on the host",
		Long: `Publish forwards a host port to a guest port of the sandbox NAME. The default
HOST_IP is 127.0.0.1, so only programs on this host can connect. Put an IPv6
address in brackets, for example [::1]:8080:3000. HOST_IP must be an IP
address. A host name such as localhost is not correct.

An address that is not a loopback address, for example 0.0.0.0, lets other
computers connect to the port. Publish then shows a warning.

When the sandbox runs, the daemon opens the host port at once. When the
sandbox is stopped, the daemon opens the host port at the next start. A host
port belongs to one sandbox only. Sandpit publishes TCP ports only.

Publish shows each port as HOST_IP:HOST_PORT -> GUEST_PORT/tcp. Use -q to
show only the host addresses.`,
		Example: `  sandpit port publish claude-my-app 8080:3000
  sandpit port publish claude-my-app 5173:5173 [::1]:5173:5173
  sandpit port publish claude-my-app 0.0.0.0:8080:3000`,
		Args:              minArgs(2, "a sandbox NAME and one or more port specs, for example 8080:3000"),
		ValidArgsFunction: a.completeFirstSandbox,
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			specs, err := parseSpecs(args[1:], parsePortSpec)
			if err != nil {
				return err
			}
			byArg := map[string]portSpec{}
			for i, s := range args[1:] {
				byArg[s] = specs[i]
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			out := []api.Port{}
			stopped := false
			err = a.each(args[1:], func(s string) error {
				p, err := c.PublishPort(cmd.Context(), name, byArg[s].apiPort())
				if err != nil {
					return err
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
			return err
		},
	}
}

func (a *app) portLsCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "ls [NAME]",
		Aliases: []string{"list"},
		Short:   "List the published ports",
		Long: `Ls shows the published ports of the sandbox NAME. With no NAME, ls shows the
published ports of all sandboxes.

The state is listening when the host port is open, and stopped when the
sandbox does not run. The state is failed when the daemon cannot open the
host port. The error column then tells why. Use -q to show only the host
addresses.`,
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
			var ports []api.Port
			if len(args) == 1 {
				if ports, err = c.ListPorts(cmd.Context(), args[0]); err != nil {
					return err
				}
				for i := range ports {
					if str(ports[i].Sandbox) == "" {
						ports[i].Sandbox = ptr(args[0])
					}
				}
			} else {
				list, err := c.ListSandboxes(cmd.Context(), nil)
				if err != nil {
					return err
				}
				for _, sb := range list {
					if sb.Ports == nil {
						continue
					}
					for _, p := range *sb.Ports {
						if str(p.Sandbox) == "" {
							p.Sandbox = ptr(sb.Name)
						}
						ports = append(ports, p)
					}
				}
			}
			if ports == nil {
				ports = []api.Port{}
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
			headers := []string{"HOST", "GUEST", "STATE", "CONNECTIONS", "ERROR"}
			if len(args) == 0 {
				headers = append([]string{"SANDBOX"}, headers...)
			}
			t := newTable(a.out, headers...)
			for _, p := range ports {
				conns := ""
				if p.Connections != nil {
					conns = strconv.Itoa(*p.Connections)
				}
				row := []string{portHost(p), portGuest(p), portState(p), conns, oneLine(str(p.Error))}
				if len(args) == 0 {
					row = append([]string{str(p.Sandbox)}, row...)
				}
				t.row(row...)
			}
			return t.flush()
		},
	}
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

Rm shows each port that it removed. Use -q to show only the host addresses.`,
		Example: `  sandpit port rm claude-my-app 8080
  sandpit port rm claude-my-app [::1]:5173`,
		Args:              minArgs(2, "a sandbox NAME and one or more host ports, for example 8080"),
		ValidArgsFunction: a.completeFirstSandbox,
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			specs, err := parseSpecs(args[1:], parseHostSpec)
			if err != nil {
				return err
			}
			byArg := map[string]portSpec{}
			for i, s := range args[1:] {
				byArg[s] = specs[i]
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
			err = a.each(args[1:], func(s string) error {
				p := byArg[s]
				var err error
				if p.hostIP.IsValid() {
					err = c.UnpublishPortAddr(cmd.Context(), name, p.hostIP.String(), int(p.hostPort))
				} else {
					err = c.UnpublishPort(cmd.Context(), name, int(p.hostPort))
				}
				if err != nil {
					return err
				}
				var gone []api.Port
				for _, pt := range before {
					if p.matches(pt) {
						gone = append(gone, pt)
					}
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
