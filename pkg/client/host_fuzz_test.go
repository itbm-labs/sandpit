package client

import (
	"slices"
	"strings"
	"testing"
)

func TestParseHost(t *testing.T) {
	good := []struct {
		in   string
		want daemonHost
	}{
		{"ssh://server", daemonHost{kind: hostSSH, hostname: "server"}},
		{"ssh://me@server", daemonHost{kind: hostSSH, user: "me", hostname: "server"}},
		{"ssh://me.you+x_y-z@my_host.example.com:2222/run/user/1000/sandpitd-remote.sock",
			daemonHost{kind: hostSSH, user: "me.you+x_y-z", hostname: "my_host.example.com", port: "2222", socket: "/run/user/1000/sandpitd-remote.sock"}},
		{"ssh://192.0.2.1/", daemonHost{kind: hostSSH, hostname: "192.0.2.1"}},
		{"ssh://[2001:db8::1]:22", daemonHost{kind: hostSSH, hostname: "2001:db8::1", port: "22"}},
		{"tcp://server:7443", daemonHost{kind: hostTCP, hostname: "server", port: "7443"}},
		{"tcp://[::1]:7443/", daemonHost{kind: hostTCP, hostname: "::1", port: "7443"}},
		{" tcp://192.0.2.1:1 ", daemonHost{kind: hostTCP, hostname: "192.0.2.1", port: "1"}},
		{"https://sandpit.example.com", daemonHost{kind: hostHTTP, hostname: "sandpit.example.com"}},
		{"https://sandpit.example.com:443/", daemonHost{kind: hostHTTP, hostname: "sandpit.example.com"}},
		{"https://[2001:db8::1]:8443", daemonHost{kind: hostHTTP, hostname: "2001:db8::1", port: "8443"}},
		{"http://127.0.0.1:7780", daemonHost{kind: hostHTTP, hostname: "127.0.0.1", port: "7780", plain: true}},
		{"http://127.8.9.1:80/", daemonHost{kind: hostHTTP, hostname: "127.8.9.1", port: "80", plain: true}},
		{"http://[::1]:7780", daemonHost{kind: hostHTTP, hostname: "::1", port: "7780", plain: true}},
		{"http://LocalHost:7780", daemonHost{kind: hostHTTP, hostname: "LocalHost", port: "7780", plain: true}},
	}
	for _, tt := range good {
		got, err := parseHost(tt.in)
		if err != nil || got != tt.want {
			t.Errorf("parseHost(%q) = %+v, %v; want %+v", tt.in, got, err, tt.want)
		}
	}
	bad := []string{
		"ssh://-oProxyCommand=sh",
		"ssh://-me@server",
		"ssh://me@-server",
		"ssh://@server",
		"ssh://me:hunter2@server",
		"ssh://server?x=1",
		"ssh://server#x",
		"ssh://server:",
		"ssh://server:0",
		"ssh://server:022",
		"ssh://server:65536",
		"ssh://server:x",
		"ssh://ser ver",
		"ssh://server/rel;rm -rf",
		"ssh://server/a$(id)",
		"ssh://server/a b",
		"ssh://server/a`id`",
		"ssh://server/" + strings.Repeat("a", maxRemotePath),
		"ssh://.server",
		"ssh://ser%2Fver",
		"ssh://m%20e@server",
		"ssh://[fe80::1%25eth0]",
		"ssh://[192.0.2.1]",
		"ssh://",
		"ssh:///socket",
		"ssh:server",
		"ssh://sérver",
		"ssh://ser\nver",
		"tcp://server",
		"tcp://server:",
		"tcp://me@server:1",
		"tcp://server:1/path",
		"tcp://server:1?x",
		"tcp://-server:1",
		"tcp://:7443",
		"tcp://" + strings.Repeat("a", maxHostname+1) + ":1",
		"SSH://server",
		"http://server",
		"http://server:7780",
		"http://192.0.2.1:7780",
		"http://0.0.0.0:7780",
		"http://[::]:7780",
		"http://[::ffff:127.0.0.1]:7780",
		"http://127.1:7780",
		"http://localhost.example.com:7780",
		"http://127.0.0.1.example.com:7780",
		"http://127.0.0.1",
		"http://127.0.0.1:",
		"http://127.0.0.1:0",
		"https://me@server",
		"https://me:hunter2@server",
		"https://server/path",
		"https://server?x=1",
		"https://server#x",
		"https://server:99999",
		"https://-server",
		"https://",
		"HTTPS://server",
	}
	for _, in := range bad {
		got, err := parseHost(in)
		if err == nil {
			t.Errorf("parseHost(%q) = %+v, want an error", in, got)
			continue
		}
		if strings.Contains(err.Error(), "hunter2") {
			t.Errorf("parseHost(%q): the error has the password: %v", in, err)
		}
	}
}

// FuzzParseHost checks that parseHost never panics, that an accepted remote
// host gives a safe argument list for ssh, and that the normal form of a
// host gives the same host again.
func FuzzParseHost(f *testing.F) {
	for _, s := range []string{
		"ssh://server", "ssh://me@server:2222/run/x.sock", "ssh://[2001:db8::1]:22/",
		"tcp://server:7443", "tcp://[::1]:1", "unix:///run/x.sock", "/run/y.sock",
		`unix://C:\run\x.sock`, "unix:///C:/run/x.sock", `C:\x.sock`,
		"npipe:////./pipe/x", "ssh://-x", "ssh://me:pw@server", "tcp://server", "foo://x",
		"https://server", "https://server:443/", "https://[::1]:8443", "http://127.0.0.1:7780", "http://localhost:80", "https://me:pw@server",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if strings.TrimSpace(s) == "" {
			return // the local daemon: the result depends on the environment
		}
		h, err := parseHost(s)
		if err != nil {
			return
		}
		switch h.kind {
		case hostLocal:
			if h.socket == "" {
				t.Fatalf("local host %q with no socket", s)
			}
		case hostSSH:
			if h.hostname == "" || strings.HasPrefix(h.hostname, "-") || strings.HasPrefix(h.user, "-") {
				t.Fatalf("ssh host %q: %+v", s, h)
			}
			if h.socket != "" && !validRemotePath(h.socket) {
				t.Fatalf("ssh host %q: socket %q", s, h.socket)
			}
			args := h.dialStdioArgs()
			i := slices.Index(args, "--")
			if i < 0 || slices.Contains(args[i+1:], "--") {
				t.Fatalf("ssh arguments %q", args)
			}
			if dest := args[i+1]; strings.HasPrefix(dest, "-") {
				t.Fatalf("ssh destination %q", dest)
			}
			for _, a := range args[:i] {
				if a != "-o" && a != "BatchMode=yes" && a != "-p" && a != h.port {
					t.Fatalf("ssh option %q in %q", a, args)
				}
			}
			// The words after the destination go to a shell on the server.
			for _, a := range args[i+2:] {
				if a == "" || !shellSafe(a) {
					t.Fatalf("ssh word %q in %q", a, args)
				}
			}
		case hostTCP:
			if h.hostname == "" || !validPort(h.port) || strings.HasPrefix(h.hostname, "-") {
				t.Fatalf("tcp host %q: %+v", s, h)
			}
		case hostHTTP:
			if h.hostname == "" || strings.HasPrefix(h.hostname, "-") || h.port != "" && !validPort(h.port) {
				t.Fatalf("https host %q: %+v", s, h)
			}
			if h.plain && (!loopbackName(h.hostname) || h.port == "") {
				t.Fatalf("http host %q: %+v", s, h)
			}
		}
		again, err := parseHost(h.String())
		if err != nil || again != h {
			t.Fatalf("normal form %q of %q gives %+v, %v; want %+v", h.String(), s, again, err, h)
		}
	})
}
