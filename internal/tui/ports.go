package tui

import (
	"context"
	"errors"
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

// parsePort parses the text of the publish form: a port spec of sandpit port
// publish, or one number for the same port on both sides.
func parsePort(s string) (portfwd.Spec, error) {
	if _, err := strconv.ParseUint(s, 10, 32); err == nil {
		s += ":" + s
	}
	return portfwd.ParseSpec(s)
}

// publishForm asks for the port to publish.
func (v *detailView) publishForm() *form {
	spec := &textField{
		label: "Port",
		hint:  "HOST_PORT:GUEST_PORT, for example 8080:3000. One number is the same port on both sides. For another host address, put it first, for example 192.168.1.5:8080:3000.",
		max:   portfwd.MaxSpec,
		check: func(b []byte) string {
			if len(b) == 0 {
				return "Type a port."
			}
			_, err := parsePort(string(b))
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
			p, err := parsePort(string(b[0]))
			if err != nil {
				return func() tea.Msg { return errorMsg{what: "Cannot publish the port", err: err} }
			}
			if ip := p.Mapping().HostIP; !ip.IsLoopback() {
				v.e.ask(v.exposePrompt(p, ip))
				return nil
			}
			return v.publish(p)
		},
	}
}

// exposePrompt asks before the publish of a port that other computers can
// use.
func (v *detailView) exposePrompt(p portfwd.Spec, ip netip.Addr) prompt {
	what := ip.String() + " is not a loopback address."
	if ip.IsUnspecified() {
		what = ip.String() + " is all the addresses of the host."
	}
	return prompt{
		question: "Let other computers connect to " + p.Host() + "?",
		lines:    []string{what, "Each computer that reaches this address can connect to the port " + strconv.Itoa(int(p.GuestPort)) + " of the sandbox."},
		yesLabel: "publish",
		yes:      v.publish(p),
	}
}

// publish returns the command that publishes a port.
func (v *detailView) publish(p portfwd.Spec) tea.Cmd {
	c, ctx, name := v.e.c, v.e.ctx, v.name
	req := api.Port{HostPort: int(p.HostPort), GuestPort: int(p.GuestPort)}
	if p.HostIP.IsValid() {
		ip := p.HostIP.String()
		req.HostIp = &ip
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, callTimeout)
		defer cancel()
		out, err := c.PublishPort(ctx, name, req)
		if err != nil {
			return bothMsg(portsChangedMsg{v: v}, errorMsg{what: "Cannot publish the port", err: err})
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
