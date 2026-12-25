package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/portfwd"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// forwardSpecForm is the form of a port of "sandpit port forward".
const forwardSpecForm = "[[LOCAL_IP:]LOCAL_PORT:]PORT"

// forwardWarnEvery is the shortest time between two equal messages about
// connections that failed.
const forwardWarnEvery = 10 * time.Second

// forwardSSHConns is the largest number of ssh processes of "sandpit port
// forward" with an ssh:// host. Each forwarded connection uses one. A browser
// opens about 6 connections to one address.
const forwardSSHConns = 32

func (a *app) portForwardCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "forward NAME " + forwardSpecForm + "...",
		Short: "Forward ports of this computer to a sandbox while the command runs",
		Long: `Forward opens ports on this computer and forwards each connection to a TCP
port of the sandbox NAME. It uses the connection to the daemon, so it works
with a remote host (--host) and needs no published port. Press Ctrl-C to stop.

With only PORT, the local port has the same number. LOCAL_PORT and PORT can
be ranges with the same number of ports. The default LOCAL_IP is 127.0.0.1. LOCAL_IP must be a loopback address, so that other computers cannot
connect.

You can start the command before the server in the sandbox. Until the server
listens, the command closes each connection and tells why.

A token of the daemon needs the scope run. The daemon permits 128 connections
to each sandbox at the same time. With an ssh:// host, each connection is one
ssh process, and the command runs at most 32 at the same time.`,
		Example: `  sandpit port forward claude-my-app 3000
  sandpit port forward claude-my-app 8080:3000 5432
  sandpit --host build port forward claude-my-app 3000`,
		Args:              minArgs(2, "a sandbox NAME and one or more ports, for example 3000 or 8080:3000"),
		ValidArgsFunction: a.completeFirstSandbox,
		RunE: func(cmd *cobra.Command, args []string) error {
			maps, err := parseForwardSpecs(args[1:])
			if err != nil {
				return err
			}
			a.sshConns = forwardSSHConns
			c, err := a.client()
			if err != nil {
				return err
			}
			ctx, stop := a.signalContext(cmd.Context())
			defer stop()
			if err := c.CheckPortConnect(ctx, args[0]); err != nil {
				return followErr(ctx, true, err)
			}
			return a.forwardPorts(ctx, c, args[0], maps)
		},
	}
}

// parseForwardSpecs reads the ports of the command.
func parseForwardSpecs(specs []string) ([]portfwd.Mapping, error) {
	out := make([]portfwd.Mapping, 0, len(specs))
	for _, s := range specs {
		full := s
		if port, proto, _ := strings.Cut(s, "/"); !strings.Contains(port, ":") {
			full = port + ":" + port // The same port on both sides.
			if proto != "" {
				full += "/" + proto
			}
		}
		ports, err := parsePortSpec(full)
		if err != nil {
			return nil, err
		}
		for _, p := range ports {
			if p.hostPort == 0 {
				return nil, &sandpitError{msg: fmt.Sprintf("bad port %q: the local port must be from 1 to 65535", clean(s)),
					hint: "Give the local port, for example 8080:3000."}
			}
			m := p.spec().Mapping()
			if !m.HostAddr().Addr().IsLoopback() {
				return nil, &sandpitError{msg: fmt.Sprintf("bad port %q: the local address must be a loopback address, for example 127.0.0.1", clean(s)),
					hint: "To let other computers connect, publish the port on the host of the daemon: sandpit port publish"}
			}
			for _, o := range out {
				if o.Overlaps(m) {
					return nil, &sandpitError{msg: fmt.Sprintf("two ports use the local address %s", m.HostAddr()), hint: "Give another local port, for example 8080:3000."}
				}
			}
			out = append(out, m)
		}
	}
	return out, nil
}

// forwardPorts forwards the ports until ctx ends.
func (a *app) forwardPorts(ctx context.Context, c *client.Client, name string, maps []portfwd.Mapping) error {
	report := forwardReport{a: a, last: map[string]time.Time{}}
	failed := make(chan error, 1)
	f := portfwd.NewForwarder(portfwd.DialerFunc(func(dctx context.Context, port uint16) (portfwd.GuestConn, error) {
		conn, err := c.DialPort(dctx, name, int(port))
		if err != nil {
			if ctx.Err() == nil {
				report.failure(err)
			}
			return nil, err
		}
		return conn, nil
	}), portfwd.Options{
		OnFailure: func(s portfwd.Status) {
			select {
			case failed <- s.Err:
			default:
			}
		},
	})
	defer f.CloseAll()
	for _, m := range maps {
		if err := f.Open(ctx, m); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			var pe *portfwd.Error
			if errors.As(err, &pe) {
				// The package says "the daemon" for the program that listens.
				return &sandpitError{msg: strings.ReplaceAll(pe.Message, "the daemon", "this command"), hint: strings.ReplaceAll(pe.Hint, "host port", "local port")}
			}
			return err
		}
	}
	type forward struct {
		Sandbox string `json:"sandbox"`
		Local   string `json:"local"`
		Port    uint16 `json:"port"`
	}
	list := make([]forward, 0, len(maps))
	for _, m := range maps {
		list = append(list, forward{name, m.HostAddr().String(), m.GuestPort})
	}
	if a.jsonOut() {
		if err := a.printJSONLine(list); err != nil {
			return err
		}
	} else {
		for _, x := range list {
			text := x.Local
			if !a.quiet {
				text = fmt.Sprintf("%s -> %d/tcp", x.Local, x.Port)
			}
			if _, err := fmt.Fprintln(a.out, text); err != nil {
				return err
			}
		}
		a.infof("Forwarding to sandbox %s. Press Ctrl-C to stop.", clean(name))
	}
	select {
	case <-ctx.Done():
		return nil
	case err := <-failed:
		return &cmdError{msg: "a local port failed: " + err.Error()}
	}
}

// forwardReport tells the user why connections fail. A browser tries again
// and again, so the same message comes at most one time in forwardWarnEvery.
type forwardReport struct {
	a    *app
	mu   sync.Mutex
	last map[string]time.Time
}

func (r *forwardReport) failure(err error) {
	_, msg, hint := classify(err)
	text := oneLine(msg)
	if hint != "" {
		text += ". " + oneLine(hint)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	for k, t := range r.last {
		if now.Sub(t) >= forwardWarnEvery {
			delete(r.last, k)
		}
	}
	if _, ok := r.last[text]; ok {
		return
	}
	r.last[text] = now
	r.a.warnf("%s", text)
}
