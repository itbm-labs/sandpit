package tui

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"

	"github.com/itbm-labs/sandpit/internal/portfwd"
	"github.com/itbm-labs/sandpit/internal/termtext"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// This file has the actions of the Ports part of the detail view: publish a
// guest port on the host, and remove a published port.

// portKeys are the keys of the Ports part.
type portKeys struct {
	nav         navKeys
	publish, rm key.Binding
}

func newPortKeys() portKeys {
	return portKeys{
		nav:     newNavKeys(),
		publish: key.NewBinding(key.WithKeys("p"), key.WithHelp("p", "publish")),
		rm:      key.NewBinding(key.WithKeys("x"), key.WithHelp("x", "remove")),
	}
}

// portIP returns the host address of a published port, for the API and for
// the screen.
func portIP(p api.Port) string {
	if ip := orEmpty(p.HostIp); ip != "" {
		return ip
	}
	return portfwd.DefaultHostIP().String()
}

// portHost returns the host address and the host port of a published port,
// for example 127.0.0.1:8080. The text is clean.
func portHost(p api.Port) string {
	return termtext.OneLine(net.JoinHostPort(portIP(p), strconv.Itoa(p.HostPort)), maxText)
}

func (v *detailView) portKeysOf() []string {
	keys := make([]string, len(v.ports))
	for i, p := range v.ports {
		keys[i] = portHost(p)
	}
	return keys
}

// portsHeight is the number of ports on the screen: the body less the line
// of the parts and the header.
func (v *detailView) portsHeight() int { return max(v.e.bodyHeight-2, 1) }

// portsKey handles a key of the Ports part.
func (v *detailView) portsKey(k tea.KeyPressMsg) tea.Cmd {
	km := v.portKeys
	if v.portsNav.key(k, km.nav, v.portKeysOf(), v.portsHeight()) {
		return nil
	}
	switch {
	case key.Matches(k, km.publish):
		v.portForm = v.publishForm()
	case key.Matches(k, km.rm) && len(v.ports) > 0:
		v.e.ask(v.removePortPrompt(v.ports[v.portsNav.index(v.portKeysOf())]))
	}
	return nil
}

// publishForm asks for the port to publish.
func (v *detailView) publishForm() *form {
	spec := &textField{
		label: "Port",
		hint:  "HOST_PORT:GUEST_PORT, for example 8080:3000. With only the port of the sandbox, the daemon selects a free host port. For another host address, put it first, for example 192.168.1.5:8080:3000.",
		max:   portfwd.MaxSpec,
		check: func(b []byte) string {
			if len(b) == 0 {
				return "Type a port."
			}
			_, err := portfwd.ParseSpec(string(b))
			var pe *portfwd.Error
			switch {
			case errors.As(err, &pe):
				return termtext.OneLine(pe.Message+". "+pe.Hint, maxErrorText)
			case err != nil:
				return termtext.OneLine(err.Error(), maxErrorText)
			}
			return ""
		},
	}
	return &form{
		title:       "Publish a port of " + termtext.OneLine(v.name, maxText),
		lines:       []string{"The host port listens on 127.0.0.1, so only programs on the computer of the daemon can connect."},
		submitLabel: "publish",
		fields:      []*textField{spec},
		submit: func(b [][]byte) tea.Cmd {
			specs, err := portfwd.ParseSpec(string(b[0]))
			if err != nil {
				return func() tea.Msg { return errorMsg{what: "Cannot publish the port", err: err} }
			}
			// The ports of a range have the same host address.
			if ip := specs[0].Mapping().HostIP; !ip.IsLoopback() {
				v.e.ask(v.exposePrompt(specs, ip))
				return nil
			}
			return v.publish(specs)
		},
	}
}

// exposePrompt asks before the publish of ports that other computers can
// use.
func (v *detailView) exposePrompt(specs []portfwd.Spec, ip netip.Addr) prompt {
	what := ip.String() + " is not a loopback address."
	if ip.IsUnspecified() {
		what = ip.String() + " is all the addresses of the host."
	}
	p := specs[0]
	host, ports := p.Host(), "port "+strconv.Itoa(int(p.GuestPort))
	if p.HostPort == 0 {
		host = "a free port of " + ip.String()
	}
	if n := len(specs); n > 1 {
		host = count(n, "port", "ports") + " of " + ip.String()
		ports = fmt.Sprintf("ports %d to %d", p.GuestPort, specs[n-1].GuestPort)
	}
	return prompt{
		question: "Let other computers connect to " + host + "?",
		lines:    []string{what, "Each computer that reaches this address can connect to the " + ports + " of the sandbox."},
		yesLabel: "publish",
		yes:      v.publish(specs),
	}
}

// publish returns the command that publishes the ports of a spec. It stops at
// the first error.
func (v *detailView) publish(specs []portfwd.Spec) tea.Cmd {
	c, ctx, name := v.e.c, v.e.ctx, v.name
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, callTimeout)
		defer cancel()
		var out *api.Port
		for _, p := range specs {
			req := api.Port{HostPort: int(p.HostPort), GuestPort: int(p.GuestPort)}
			if p.HostIP.IsValid() {
				ip := p.HostIP.String()
				req.HostIp = &ip
			}
			var err error
			if out, err = c.PublishPort(ctx, name, req); err != nil {
				what := "Cannot publish the port"
				if len(specs) > 1 {
					what += " " + strconv.Itoa(req.GuestPort)
				}
				return bothMsg(portsChangedMsg{v: v}, errorMsg{what: what, err: err})
			}
		}
		if len(specs) > 1 {
			// The list shows the state of each port.
			return bothMsg(portsChangedMsg{v: v}, statusMsg{text: "Published " + count(len(specs), "port", "ports") + "."})
		}
		host := portHost(*out)
		switch {
		case out.State != nil && *out.State == api.PortStateFailed:
			return bothMsg(portsChangedMsg{v: v}, errorMsg{what: "The daemon cannot open " + host, err: textError(orEmpty(out.Error))})
		case out.State != nil && *out.State == api.PortStateStopped:
			return bothMsg(portsChangedMsg{v: v}, statusMsg{text: "Published " + host + ". The port opens when the sandbox starts."})
		}
		return bothMsg(portsChangedMsg{v: v}, statusMsg{text: "Published " + host + " for the port " + strconv.Itoa(out.GuestPort) + " of the sandbox."})
	}
}

// removePortPrompt returns the question before the remove of a published
// port.
func (v *detailView) removePortPrompt(p api.Port) prompt {
	c, ctx, name, host := v.e.c, v.e.ctx, v.name, portHost(p)
	lines := []string{"The host port closes. The program in the sandbox keeps its port " + strconv.Itoa(p.GuestPort) + "."}
	if n := p.Connections; n != nil && *n > 0 {
		lines = append(lines, count(*n, "open connection ends", "open connections end")+".")
	}
	return prompt{
		question: "Remove the published port " + host + "?",
		lines:    lines,
		yesLabel: "remove",
		yes: func() tea.Msg {
			ctx, cancel := context.WithTimeout(ctx, callTimeout)
			defer cancel()
			if err := c.UnpublishPortAddr(ctx, name, portIP(p), p.HostPort); err != nil {
				return bothMsg(portsChangedMsg{v: v}, errorMsg{what: "Cannot remove the port " + host, err: err})
			}
			return bothMsg(portsChangedMsg{v: v}, statusMsg{text: "Removed the published port " + host + "."})
		},
	}
}

// portsChangedMsg tells that the view published or removed a port.
type portsChangedMsg struct{ v *detailView }

// portMarker returns the start of a row of the ports.
func portMarker(selected bool) string {
	if selected {
		return "> "
	}
	return strings.Repeat(" ", colMarker)
}
