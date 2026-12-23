package hostopen

import (
	"context"
	"errors"
	"net/url"
	"testing"
)

func TestCheckVNCURL(t *testing.T) {
	good := map[string]string{
		"vnc://127.0.0.1:5900":  "vnc://127.0.0.1:5900",
		"vnc://127.0.0.1:5900/": "vnc://127.0.0.1:5900",
		"vnc://127.9.8.7:1":     "vnc://127.9.8.7:1",
		"vnc://[::1]:65535":     "vnc://[::1]:65535",
	}
	for raw, want := range good {
		got, err := checkVNCURL(mustURL(t, raw))
		if err != nil || got != want {
			t.Errorf("checkVNCURL(%q) = %q, %v; want %q", raw, got, err, want)
		}
	}
	for _, raw := range []string{
		"https://127.0.0.1:5900",
		"vnc://localhost:5900",
		"vnc://10.0.0.1:5900",
		"vnc://example.com:5900",
		"vnc://127.0.0.1",
		"vnc://127.0.0.1:0",
		"vnc://127.0.0.1:65536",
		"vnc://127.0.0.1:05900",
		"vnc://user:pass@127.0.0.1:5900",
		"vnc://127.0.0.1:5900/path",
		"vnc://127.0.0.1:5900?password=x",
		"vnc://127.0.0.1:5900#x",
		"vnc://[fe80::1%25eth0]:5900",
		"vnc:127.0.0.1:5900",
	} {
		if _, err := checkVNCURL(mustURL(t, raw)); !errors.Is(err, ErrVNCURL) {
			t.Errorf("checkVNCURL(%q): %v, want ErrVNCURL", raw, err)
		}
	}
	if _, err := checkVNCURL(nil); !errors.Is(err, ErrVNCURL) {
		t.Errorf("checkVNCURL(nil): %v", err)
	}
}

func TestOpenVNC(t *testing.T) {
	paths, out := fakes(t, "viewer", "browser", "failing")
	u := mustURL(t, "vnc://127.0.0.1:5901")

	// OpenVNC uses the program of the system, never BROWSER.
	o := Opener{
		Getenv: env(map[string]string{"BROWSER": paths["browser"]}),
		system: func() [][]string { return [][]string{{paths["viewer"]}} },
	}
	if err := o.OpenVNC(context.Background(), u); err != nil {
		t.Fatalf("OpenVNC: %v", err)
	}
	recs := records(t, out)
	if len(recs) != 1 || recs[0].Name != "viewer" || len(recs[0].Args) != 1 || recs[0].Args[0] != "vnc://127.0.0.1:5901" {
		t.Fatalf("records %+v", recs)
	}

	// The open command replaces the program of the system.
	o.Command = []string{paths["failing"]}
	if err := o.OpenVNC(context.Background(), u); !errors.Is(err, ErrNoOpener) {
		t.Errorf("OpenVNC with a failing command: %v, want ErrNoOpener", err)
	}
	if recs := records(t, out); len(recs) != 2 || recs[1].Name != "failing" {
		t.Errorf("records %+v", recs)
	}

	// No program gives ErrNoOpener, and a URL that is not loopback runs
	// no program.
	o = Opener{system: noSystem}
	if err := o.OpenVNC(context.Background(), u); !errors.Is(err, ErrNoOpener) {
		t.Errorf("OpenVNC with no program: %v", err)
	}
	o = Opener{system: func() [][]string { return [][]string{{paths["viewer"]}} }}
	if err := o.OpenVNC(context.Background(), &url.URL{Scheme: "vnc", Host: "192.0.2.1:5900"}); !errors.Is(err, ErrVNCURL) {
		t.Errorf("OpenVNC with a remote address: %v", err)
	}
	if recs := records(t, out); len(recs) != 2 {
		t.Errorf("records %+v", recs)
	}
}
