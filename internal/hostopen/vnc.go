package hostopen

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

// ErrVNCURL is returned for a VNC URL that is not vnc://IP:PORT with a
// loopback IP address.
var ErrVNCURL = errors.New("hostopen: the VNC URL must be vnc://127.0.0.1:PORT or vnc://[::1]:PORT")

// OpenVNC opens a vnc:// URL with the VNC viewer of the host. "sandpit
// display" uses it for --open.
//
// The URL must have a loopback IP address and a port, and no user, path,
// query or fragment: the viewer port of "sandpit display" is on this
// computer, and its password is never part of the URL. OpenVNC uses the
// open command of Opener.Command when it is set, else only the program of
// the system (xdg-open, /usr/bin/open or rundll32), not BROWSER: a web
// browser cannot open a vnc:// URL. As with Open, the URL is the last
// argument, as one item, and no shell runs. On macOS, /usr/bin/open starts
// Screen Sharing, which asks for the password.
func (o Opener) OpenVNC(ctx context.Context, u *url.URL) error {
	target, err := checkVNCURL(u)
	if err != nil {
		return err
	}
	var cands [][]string
	switch {
	case len(o.Command) > 0:
		cands, err = o.candidates()
		if err != nil {
			return err
		}
	case o.system != nil:
		cands = o.system()
	default:
		cands = systemCommands(o.lookPath, o.getenv)
	}
	if len(cands) == 0 {
		return fmt.Errorf("%w: no program to try; install a VNC viewer and open the URL in it", ErrNoOpener)
	}
	var reasons []string
	for _, argv := range cands {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := o.run(ctx, argv, target, u)
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		reasons = append(reasons, err.Error())
	}
	return fmt.Errorf("%w: %s", ErrNoOpener, strings.Join(reasons, "; "))
}

// checkVNCURL checks a VNC URL and returns the argument to give to a
// program.
func checkVNCURL(u *url.URL) (string, error) {
	if u == nil || u.Scheme != "vnc" || u.Opaque != "" || u.User != nil || u.RawQuery != "" || u.ForceQuery ||
		u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return "", ErrVNCURL
	}
	host, port, err := net.SplitHostPort(u.Host)
	if err != nil {
		return "", ErrVNCURL
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || ip.Zone() != "" || !ip.IsLoopback() {
		return "", ErrVNCURL
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
		return "", ErrVNCURL
	}
	return "vnc://" + net.JoinHostPort(ip.String(), port), nil
}
