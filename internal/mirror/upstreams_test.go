package mirror

import (
	"net/http"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/registrymap"
)

// With mirror.upstreams, a request for a registry goes to the target. The
// policy, the login and the record are for the target only.
func TestUpstreams(t *testing.T) {
	f := newFixture(t, fixtureOpts{})
	f.reg.pushImage("hub/library/app:v1")
	f.reg.take()
	f.records()
	upstreams := registrymap.Map{"index.docker.io": {Registry: testHost, Path: "hub"}}
	f.m.opts.Upstreams = func() registrymap.Map { return upstreams }

	srv := f.guest(denyHost("index.docker.io", "registry-1.docker.io"))
	resp, _ := mustDo(t, srv, http.MethodGet, "/v2/library/app/manifests/v1", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	for _, h := range f.reg.take() {
		if h.Method != http.MethodHead && h.Path != "/v2/" && !strings.HasPrefix(h.Path, "/v2/hub/library/app/") {
			t.Errorf("request %s %s", h.Method, h.Path)
		}
	}
	recs := f.records()
	if len(recs) != 1 || recs[0].Registry != testHost || recs[0].Repo != "hub/library/app" {
		t.Errorf("records %+v", recs)
	}

	// The policy of the sandbox must allow the target.
	denied := f.guest(denyHost(testHost))
	f.m.Forget("")
	resp, body := mustDo(t, denied, http.MethodGet, "/v2/library/app/manifests/v1", nil)
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(body), testHost) {
		t.Errorf("denied target: %d %s", resp.StatusCode, body)
	}
	// Another registry stays as it is.
	resp, _ = mustDo(t, srv, http.MethodGet, "/v2/hub/library/app/manifests/v1?ns="+testHost, nil)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("registry with no entry: %d", resp.StatusCode)
	}
}
