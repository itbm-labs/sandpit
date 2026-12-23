package cli

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/display"
	"github.com/itbm-labs/sandpit/internal/hostopen"
	"github.com/itbm-labs/sandpit/internal/mcpserve"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// Limits of the viewer port of "sandpit display".
const (
	// displayHandshakeTimeout is how long a viewer has for the RFB
	// handshake, and how long the CLI waits for the guest VNC server.
	displayHandshakeTimeout = 30 * time.Second
	// displayAuthDelay is the wait after a wrong password. It makes a
	// program that tries many passwords slow.
	displayAuthDelay = time.Second
	// displayHandshakes is the number of viewer handshakes at the same
	// time. The CLI closes a connection that comes when all are in use.
	displayHandshakes = 2
)

// openVNC opens a vnc:// URL in the VNC viewer of the host. Tests replace
// it.
var openVNC = func(ctx context.Context, getenv func(string) string, u *url.URL) error {
	return hostopen.Opener{Getenv: getenv}.OpenVNC(ctx, u)
}

// displayRowText is the Display row of inspect.
func displayRowText(name string, d *api.DisplaySize) string {
	return display.Size{Width: d.Width, Height: d.Height}.String() + " (connect with: sandpit display " + name + ")"
}

// displayAddress is the JSON output of "sandpit display".
type displayAddress struct {
	Sandbox  string `json:"sandbox"`
	URL      string `json:"url"`
	Address  string `json:"address"`
	Password string `json:"password"`
	Width    int    `json:"width,omitempty"`
	Height   int    `json:"height,omitempty"`
}

func (a *app) displayCmd() *cobra.Command {
	var (
		listen string
		open   bool
	)
	cmd := &cobra.Command{
		Use:   "display NAME",
		Short: "Show the screen of a sandbox in a VNC viewer",
		Long: `Display opens a VNC viewer port on this computer for the virtual screen of
a sandbox. The sandbox must have a display: make it with sandpit run
--display or sandpit create --display.

The command prints a vnc:// address and a password. Open the address in a
VNC viewer and give the password. The password is new each time and works
only while the command runs. Other users of this computer can connect to a
loopback port, so the viewer must give the password. Press Ctrl-C to stop.

The command uses the API, so it also works with a remote host (--host). The
viewer port is always on this computer.

--open starts the VNC viewer of the system with the address. The viewer
asks for the password.`,
		Example: `  sandpit run --display claude
  sandpit display claude-myproject
  sandpit display claude-myproject --listen 127.0.0.1:5901 --open`,
		Args:              exactArgs(1, "one sandbox NAME"),
		ValidArgsFunction: a.completeSandboxes,
		RunE: func(cmd *cobra.Command, args []string) error {
			ln, err := mcpserve.ListenLoopback(listen)
			if err != nil {
				if isAddrError(err) {
					return usagef(cmd, "--listen: %s", strings.TrimPrefix(err.Error(), "mcpserve: "))
				}
				return &cmdError{msg: "cannot listen on " + clean(listen) + ": " + err.Error()}
			}
			defer ln.Close()
			ctx, stop := a.signalContext(cmd.Context())
			defer stop()
			return a.display(ctx, args[0], ln, open)
		},
	}
	cmd.Flags().StringVar(&listen, "listen", "127.0.0.1:0", "the loopback address and port of the viewer port; port 0 picks a free port")
	cmd.Flags().BoolVar(&open, "open", false, "open the address in the VNC viewer of the system")
	return cmd
}

// display runs "sandpit display" on the listener ln until ctx ends.
func (a *app) display(ctx context.Context, name string, ln net.Listener, open bool) error {
	c, err := a.client()
	if err != nil {
		return err
	}
	st, err := c.SandboxDisplay(ctx, name)
	if err != nil {
		return err
	}
	name = st.Sandbox
	switch {
	case !st.Enabled:
		return &sandpitError{
			msg:  fmt.Sprintf("sandbox %s has no display", clean(name)),
			hint: "The display is fixed at create. Make a new sandbox with a display: " + a.sandpitCmd("run --display"),
		}
	case st.State == api.SandboxDisplayStateOff:
		return &sandpitError{
			msg:  fmt.Sprintf("sandbox %s is not running", clean(name)),
			hint: "Start it with: " + a.sandpitCmd("start "+name),
		}
	case st.State == api.SandboxDisplayStateFailed:
		why := "no reason given"
		if st.Error != nil && *st.Error != "" {
			why = oneLine(*st.Error)
		}
		a.warnf("the VNC server of sandbox %s is not ready: %s. The guest agent tries again.", clean(name), why)
	case st.State == api.SandboxDisplayStateStarting:
		a.infof("The VNC server of sandbox %s starts.", clean(name))
	}

	password, err := display.NewPassword(rand.Reader)
	if err != nil {
		return &cmdError{msg: "cannot make a password: " + err.Error()}
	}
	addr := ln.Addr().String()
	u := &url.URL{Scheme: "vnc", Host: addr}
	out := displayAddress{Sandbox: name, URL: u.String(), Address: addr, Password: password}
	if st.Width != nil && st.Height != nil {
		out.Width, out.Height = *st.Width, *st.Height
	}
	if a.jsonOut() {
		if err := a.printJSONLine(out); err != nil {
			return err
		}
	} else {
		// The viewer needs the address and the password, so write them
		// also with --quiet.
		fmt.Fprintf(a.out, "VNC address: %s\nPassword:    %s\n", out.URL, password)
		size := ""
		if out.Width > 0 {
			size = fmt.Sprintf(" (%dx%d)", out.Width, out.Height)
		}
		a.infof("Open the address in a VNC viewer and give the password to see the screen of sandbox %s%s. The password works only while this command runs. Press Ctrl-C to stop.", clean(name), size)
	}

	var wg sync.WaitGroup
	defer wg.Wait()
	if open {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := openVNC(ctx, a.d.Getenv, u); err != nil && ctx.Err() == nil {
				a.warnf("cannot open a VNC viewer: %s. Open the address in a VNC viewer.", oneLine(err.Error()))
			}
		}()
	}
	p := &displayProxy{
		a:        a,
		c:        c,
		name:     name,
		password: password,
		slots:    make(chan struct{}, displayHandshakes),
	}
	return p.serve(ctx, ln)
}

// displayProxy carries VNC viewer connections from a loopback port to the
// display of a sandbox. It runs the RFB security handshake with each
// viewer itself: it asks for the password, and then speaks the security
// type None to the guest VNC server. After the handshake it copies the
// bytes and does not read them.
type displayProxy struct {
	a        *app
	c        *client.Client
	name     string
	password string
	// slots limits the handshakes at the same time.
	slots chan struct{}
}

// serve accepts viewers on ln until ctx ends. It returns nil at the end of
// ctx.
func (p *displayProxy) serve(ctx context.Context, ln net.Listener) error {
	var wg sync.WaitGroup
	defer wg.Wait()
	stop := context.AfterFunc(ctx, func() { _ = ln.Close() })
	defer stop()
	var delay time.Duration
	for {
		vc, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			var ne net.Error
			if errors.As(err, &ne) && !errors.Is(err, net.ErrClosed) {
				// For example too many open files: wait and try again.
				delay = min(max(2*delay, 5*time.Millisecond), time.Second)
				select {
				case <-time.After(delay):
				case <-ctx.Done():
					return nil
				}
				continue
			}
			return &cmdError{msg: "the viewer port failed: " + err.Error()}
		}
		delay = 0
		select {
		case p.slots <- struct{}{}:
		default:
			_ = vc.Close()
			p.a.warnf("closed a viewer connection from %s: %d other viewers are in the handshake", clean(vc.RemoteAddr().String()), displayHandshakes)
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			p.viewer(ctx, vc)
		}()
	}
}

// viewer serves one viewer connection. It holds a handshake slot until the
// handshake ends.
func (p *displayProxy) viewer(ctx context.Context, vc net.Conn) {
	defer vc.Close()
	from := clean(vc.RemoteAddr().String())
	guest, err := p.handshake(ctx, vc)
	if err != nil {
		if errors.Is(err, display.ErrAuth) {
			p.a.warnf("a viewer from %s gave a wrong password", from)
			select {
			case <-time.After(displayAuthDelay):
			case <-ctx.Done():
			}
		} else if ctx.Err() == nil {
			p.a.warnf("the viewer from %s cannot connect: %s", from, oneLine(err.Error()))
		}
		<-p.slots
		return
	}
	<-p.slots
	p.a.infof("A viewer from %s connected.", from)
	pipeDisplay(ctx, vc, guest)
	p.a.infof("The viewer from %s disconnected.", from)
}

// handshake runs the RFB handshake with the viewer vc and with the guest
// VNC server. It opens the guest connection only after the viewer gave the
// right password. It returns the guest connection: the next message on vc
// is the ClientInit message of the viewer, for the guest.
func (p *displayProxy) handshake(ctx context.Context, vc net.Conn) (net.Conn, error) {
	_ = vc.SetDeadline(time.Now().Add(displayHandshakeTimeout))
	stop := context.AfterFunc(ctx, func() { _ = vc.SetDeadline(time.Now()) })
	defer stop()
	var (
		guest    net.Conn
		guestErr error
	)
	srv := display.Server{
		Password: p.password,
		Ready: func() error {
			guest, guestErr = p.dialGuest(ctx)
			if guestErr != nil {
				// The viewer gets this text as the reason.
				return errors.New(apiMessage(guestErr))
			}
			return nil
		},
	}
	_, err := srv.Handshake(vc)
	if err != nil {
		if guest != nil {
			_ = guest.Close()
		}
		if guestErr != nil {
			return nil, guestErr
		}
		if errors.Is(err, display.ErrAuth) || errors.Is(err, display.ErrSecurity) || errors.Is(err, display.ErrProtocol) {
			return nil, err
		}
		return nil, fmt.Errorf("handshake with the viewer: %w", err)
	}
	_ = vc.SetDeadline(time.Time{})
	return guest, nil
}

// dialGuest opens a connection to the guest VNC server and runs the
// security handshake with security type None.
func (p *displayProxy) dialGuest(ctx context.Context) (net.Conn, error) {
	dctx, cancel := context.WithTimeout(ctx, displayHandshakeTimeout)
	defer cancel()
	g, err := p.c.DialDisplay(dctx, p.name)
	if err != nil {
		return nil, err
	}
	_ = g.SetDeadline(time.Now().Add(displayHandshakeTimeout))
	stop := context.AfterFunc(ctx, func() { _ = g.Close() })
	defer stop()
	if _, err := display.ClientHandshake(g, ""); err != nil {
		_ = g.Close()
		return nil, fmt.Errorf("the VNC server of sandbox %s: %w", p.name, err)
	}
	_ = g.SetDeadline(time.Time{})
	return g, nil
}

// pipeDisplay copies the bytes between the viewer and the guest until one
// side ends or ctx ends. Then it closes both.
func pipeDisplay(ctx context.Context, viewer, guest net.Conn) {
	done := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(guest, viewer)
		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(viewer, guest)
		done <- struct{}{}
	}()
	ended := 0
	select {
	case <-done:
		ended++
	case <-ctx.Done():
	}
	_ = viewer.Close()
	_ = guest.Close()
	// Both copies end when the connections close.
	for ; ended < 2; ended++ {
		<-done
	}
}
