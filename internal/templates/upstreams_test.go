package templates

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"

	"github.com/itbm-labs/sandpit/internal/registrymap"
)

// With mirror.upstreams, a pull goes to the target with TLS, and the
// template keeps the name that the user gave.
func TestPullUpstreams(t *testing.T) {
	s, _, _ := openStore(t)
	reg := registry.New(registry.Logger(log.New(io.Discard, "", 0)))
	plain := httptest.NewServer(reg)
	defer plain.Close()
	srv := httptest.NewTLSServer(reg)
	defer srv.Close()
	push(t, strings.TrimPrefix(plain.URL, "http://")+"/hub/library/app:1", testImage(t, runtime.GOARCH, nil, nil))
	s.SetTransport(&http.Transport{TLSClientConfig: &tls.Config{RootCAs: srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs}})
	m, err := registrymap.Parse(map[string]string{"docker.io": srv.URL + "/hub"})
	if err != nil {
		t.Fatal(err)
	}
	s.SetUpstreams(func() registrymap.Map { return m })

	tpl, err := s.Pull(context.Background(), "app:1", nil)
	if err != nil {
		t.Fatal(err)
	}
	if tpl.Ref != "docker.io/library/app:1" {
		t.Errorf("ref %q", tpl.Ref)
	}
	// A digest pin goes to the same repository, and the store checks it.
	if tpl, err = s.Pull(context.Background(), "app@"+tpl.Digest, nil); err != nil {
		t.Errorf("pull with a digest: %v (%+v)", err, tpl)
	}
	_, err = s.Pull(context.Background(), "app:none", nil)
	if err == nil || !strings.Contains(err.Error(), "docker.io/library/app:none") || !strings.Contains(err.Error(), "mirror.upstreams") {
		t.Errorf("an image that the target does not have: %v", err)
	}
	// The error names the two registries for the hint of the caller.
	checkUpstream := func(what string, err error) {
		t.Helper()
		var ue *UpstreamError
		var te *transport.Error
		if !errors.As(err, &ue) || ue.Registry != "docker.io" || ue.Target != strings.TrimPrefix(srv.URL, "https://") || !errors.As(err, &te) {
			t.Errorf("%s: %+v, %v", what, ue, err)
		}
	}
	checkUpstream("pull", err)
	_, err = s.PullKit(context.Background(), "app:none", nil)
	checkUpstream("kit", err)
	none, _ := agentLayer(t, "docker.io/test/none:1", "sandpit.invalid/none:abc", "none")
	_, err = s.Derive(context.Background(), none, nil)
	checkUpstream("base image", err)
	// The base image of an official agent template comes from the target too.
	push(t, strings.TrimPrefix(plain.URL, "http://")+"/hub/test/base:1", testImage(t, runtime.GOARCH, nil, map[string]string{"etc/base": "base"}))
	o, _ := agentLayer(t, "docker.io/test/base:1", "sandpit.invalid/one:abc", "one")
	if tpl, err := s.Derive(context.Background(), o, nil); err != nil || tpl.Ref != "sandpit.invalid/one:abc" {
		t.Errorf("a template on a base image: %+v, %v", tpl, err)
	}
	// The image is no kit, so only the place of the requests matters.
	if _, err := s.PullKit(context.Background(), "app:1", nil); err == nil || strings.Contains(err.Error(), "index.docker.io") {
		t.Errorf("kit: %v", err)
	}
}
