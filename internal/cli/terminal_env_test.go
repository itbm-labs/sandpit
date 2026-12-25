package cli

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/client"
)

// TestClientTerminal checks that each client of the CLI sends the terminal
// of the user.
func TestClientTerminal(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("Sandpit-Terminal")
		http.Error(w, "stop", http.StatusTeapot)
	}))
	defer srv.Close()
	full := map[string]string{"COLORTERM": "truecolor", "TERM": "xterm-kitty", "TERM_PROGRAM": "WezTerm", "TERM_PROGRAM_VERSION": "20240203-110809"}
	all := "COLORTERM=truecolor; TERM_PROGRAM=WezTerm; TERM_PROGRAM_VERSION=20240203-110809"
	toServer := client.WithHTTPClient(&http.Client{Transport: hostTransport(srv.Listener.Addr().String())})
	for _, tc := range []struct {
		name string
		env  map[string]string
		term bool
		want string
	}{
		{"terminal", full, true, all},
		{"no terminal", full, false, all},
		{"terminal with no variables", map[string]string{"TERM": "xterm"}, true, "none"},
		{"script", nil, false, ""},
	} {
		d := newApp(Deps{Getenv: func(k string) string { return tc.env[k] }, Terminal: &fakeTerm{isTerm: tc.term}}).d
		c, err := d.NewClientOptions("unix:///run/x.sock", toServer)
		if err != nil {
			t.Fatal(err)
		}
		got = ""
		if _, err := c.StartSandbox(t.Context(), "box"); err == nil {
			t.Fatal("no error")
		}
		if got != tc.want {
			t.Errorf("%s: header %q, want %q", tc.name, got, tc.want)
		}
	}
}

// hostTransport sends each request to the address.
type hostTransport string

func (h hostTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.URL.Host = string(h)
	return http.DefaultTransport.RoundTrip(r)
}
