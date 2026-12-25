package cli

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// This file tells the user which ports programs in a sandbox listen on and
// that are not published: the message at the end of run and attach, and the
// rows of port ls and inspect. The ports come from the guest, so all their
// text goes through clean or oneLine, and nothing publishes a port with no
// answer of the user.

const (
	// portHintTimeout limits the requests of portHint before its message.
	portHintTimeout = 5 * time.Second
	// maxHintPorts is the largest number of ports in the message.
	maxHintPorts = 8
	// notPublished is the state of a listening port that is not published.
	notPublished = "listening, not published"
	// autoPublished is the state of an open port that the daemon published
	// itself (ports.auto_publish).
	autoPublished = "listening, auto-published"
)

// unpublishedPorts returns the ports that programs in sb listen on and that
// are not published, sorted by port. It leaves out the ports of the coding
// agent itself, for example of its login.
func unpublishedPorts(sb *api.Sandbox) []api.ListeningPort {
	if sb == nil || sb.ListeningPorts == nil {
		return nil
	}
	var out []api.ListeningPort
	for _, p := range *sb.ListeningPorts {
		if !p.Published && (p.Agent == nil || !*p.Agent) {
			out = append(out, p)
		}
	}
	slices.SortStableFunc(out, func(x, y api.ListeningPort) int { return x.GuestPort - y.GuestPort })
	return out
}

// listeningProgram returns the name of the program that listens on the
// guest port of sb, or "".
func listeningProgram(sb *api.Sandbox, guestPort int) string {
	if sb.ListeningPorts == nil {
		return ""
	}
	for _, p := range *sb.ListeningPorts {
		if p.GuestPort == guestPort {
			return oneLine(str(p.Process))
		}
	}
	return ""
}

// listeningText returns a listening port for a message, for example
// 5173 (node).
func listeningText(p api.ListeningPort) string {
	s := strconv.Itoa(p.GuestPort)
	if name := oneLine(str(p.Process)); name != "" {
		s += " (" + name + ")"
	}
	return s
}

// portHint tells the user, after an attach ends, which ports programs in
// the sandbox listen on and that are not published, and the command that
// publishes them. With ports.auto_publish: ask, it asks the user and
// publishes them. It prints nothing when there is no such port, when the
// sandbox does not run any more, and when the daemon does not answer.
func (a *app) portHint(ctx context.Context, c *client.Client, name string) {
	if a.quiet {
		return
	}
	hctx, cancel := context.WithTimeout(ctx, portHintTimeout)
	defer cancel()
	sb, err := c.GetSandbox(hctx, name)
	if err != nil {
		return
	}
	ports := unpublishedPorts(sb)
	if len(ports) == 0 {
		return
	}
	more := max(len(ports)-maxHintPorts, 0)
	ports = ports[:len(ports)-more]
	texts := make([]string, 0, len(ports)+1)
	command := "sandpit port publish " + name
	for _, p := range ports {
		texts = append(texts, listeningText(p))
		command += " " + strconv.Itoa(p.GuestPort)
	}
	one := len(ports) == 1
	if one {
		a.infof("Port %s listens in sandbox %s and is not published.", texts[0], clean(name))
	} else {
		if more > 0 {
			texts = append(texts, fmt.Sprintf("%d more", more))
		}
		last := len(texts) - 1
		a.infof("The ports %s and %s listen in sandbox %s and are not published.", strings.Join(texts[:last], ", "), texts[last], clean(name))
		if more > 0 {
			a.infof("See all ports with: sandpit port ls %s", clean(name))
		}
	}
	when := ""
	if a.canAsk() && a.asksToPublish(hctx, c) {
		if a.askPublish(ctx, c, name, ports) {
			return
		}
		when = " later"
	}
	if one {
		a.infof("Publish it%s with: %s", when, clean(command))
		return
	}
	a.infof("Publish them%s with: %s", when, clean(command))
}

// asksToPublish tells if ports.auto_publish of the daemon is ask.
func (a *app) asksToPublish(ctx context.Context, c *client.Client) bool {
	s, err := c.DaemonSettings(ctx)
	return err == nil && s.PortsAutoPublish != nil && *s.PortsAutoPublish == api.PortsAutoPublishAsk
}

// askPublish asks the user if the daemon must publish the listening ports
// of the sandbox name, and publishes them on free host ports of 127.0.0.1.
// It returns false when the user does not want it.
func (a *app) askPublish(ctx context.Context, c *client.Client, name string, ports []api.ListeningPort) bool {
	ctx, cancel := a.signalContext(ctx)
	defer cancel()
	q := "Publish them on this computer (127.0.0.1)?"
	if len(ports) == 1 {
		q = "Publish it on this computer (127.0.0.1)?"
	}
	if c.Remote() {
		q = strings.Replace(q, "this computer", "the server", 1)
	}
	if yes, err := a.askYesNo(ctx, q); err != nil || !yes {
		return false
	}
	var out []api.Port
	for _, p := range ports {
		got, err := c.PublishPort(ctx, name, portSpec{guestPort: uint16(min(max(p.GuestPort, 0), 65535))}.apiPort())
		if err != nil {
			a.warnf("cannot publish the port %d of sandbox %s: %s", p.GuestPort, clean(name), clean(err.Error()))
			continue
		}
		out = append(out, *got)
	}
	a.showPublished(c, name, out)
	return true
}
