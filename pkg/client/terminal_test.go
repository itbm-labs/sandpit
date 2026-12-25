package client

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// TestWithTerminal checks the header of the terminal: the requests that can
// start a session have it, and the other requests do not.
func TestWithTerminal(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  map[string]string
		want string
	}{
		{"terminal", map[string]string{"COLORTERM": "truecolor", "TERM_PROGRAM": "iTerm.app"}, "COLORTERM=truecolor; TERM_PROGRAM=iTerm.app"},
		{"other names and values", map[string]string{"HOME": "/home/me", "COLORTERM": "a\r\nX: y"}, "none"},
		{"a terminal with no variables", map[string]string{}, "none"},
		{"nothing", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := map[string][]string{}
			stop := errors.New("stop")
			hc := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				got[r.Method+" "+r.URL.Path] = r.Header.Values("Sandpit-Terminal")
				return nil, stop
			})}
			c, err := New("unix:///run/x.sock", WithHTTPClient(hc), WithTerminal(tc.env))
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			_, err1 := c.CreateSandbox(ctx, api.SandboxCreate{Agent: "shell"})
			_, err2 := c.StartSandbox(ctx, "box")
			_, err3 := c.CreateExec(ctx, "box", api.ExecCreate{})
			_, err4 := c.RecreateSandbox(ctx, "box", api.SandboxRecreate{})
			_, err5 := c.StopSandbox(ctx, "box", nil)
			for _, err := range []error{err1, err2, err3, err4, err5} {
				if !errors.Is(err, stop) {
					t.Fatalf("error %v", err)
				}
			}
			for _, path := range []string{"", "/box/start", "/box/exec", "/box/recreate"} {
				h, ok := got["POST /v1/sandboxes"+path]
				if !ok || strings.Join(h, "|") != tc.want {
					t.Errorf("%q: header %q, want %q", path, h, tc.want)
				}
			}
			if h := got["POST /v1/sandboxes/box/stop"]; h != nil {
				t.Errorf("the stop has the header %q", h)
			}
		})
	}
}
