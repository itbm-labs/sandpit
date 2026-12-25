package mirror

import (
	"bytes"
	"io"
	"net/http"
	"testing"

	v1 "github.com/google/go-containerregistry/pkg/v1"

	"github.com/itbm-labs/sandpit/internal/registrymap"
)

// localImage is a LocalImages with one image.
type localImage struct {
	repo, tag string
	img       v1.Image
	badType   bool
}

type nopSeekCloser struct{ *bytes.Reader }

func (nopSeekCloser) Close() error { return nil }

func (l *localImage) LocalManifest(registry, repo, ref string) (string, string, []byte, bool) {
	d, _ := l.img.Digest()
	if registry != testHost || repo != l.repo || ref != l.tag && ref != d.String() {
		return "", "", nil, false
	}
	b, _ := l.img.RawManifest()
	mt, _ := l.img.MediaType()
	if l.badType {
		mt = "text/html"
	}
	return d.String(), string(mt), b, true
}

func (l *localImage) LocalBlob(registry, repo, digest string) (io.ReadSeekCloser, int64, bool) {
	h, err := v1.NewHash(digest)
	if err != nil || registry != testHost || repo != l.repo {
		return nil, 0, false
	}
	if cn, _ := l.img.ConfigName(); cn == h {
		b, _ := l.img.RawConfigFile()
		return nopSeekCloser{bytes.NewReader(b)}, int64(len(b)), true
	}
	layer, err := l.img.LayerByDigest(h)
	if err != nil {
		return nil, 0, false
	}
	rc, _ := layer.Compressed()
	defer rc.Close()
	b, _ := io.ReadAll(rc)
	return nopSeekCloser{bytes.NewReader(b)}, int64(len(b)), true
}

// TestBuilderHandler checks that a builder gets the images of the host with
// no request to a registry, also when the policy refuses each host, and that
// another image comes from the registry.
func TestBuilderHandler(t *testing.T) {
	f := newFixture(t, fixtureOpts{})
	local := &localImage{repo: "test/base", tag: "1", img: f.reg.pushImage("test/base:1")}
	remoteImg := f.reg.pushImage("test/other:1")
	f.m.opts.Local = local
	f.reg.take()

	denied := httptestServer(t, f.m.BuilderHandler("b1", &policyRT{base: f.reg.transport(), deny: denyHost(testHost)}, f.record))
	got := pull(t, denied, "test/base:1")
	if a, _ := got.Digest(); a.String() == "" {
		t.Error("no image")
	}
	if hs := f.reg.take(); len(hs) != 0 {
		t.Errorf("the registry got %+v", hs)
	}
	recs := f.records()
	if len(recs) < 3 {
		t.Errorf("%d records", len(recs))
	}
	for _, r := range recs {
		if r.Kind != KindPing && (!r.Local || r.Cached || r.Error != "") {
			t.Errorf("record %+v", r)
		}
	}
	// mirror.upstreams changes only the requests to a registry.
	f.m.opts.Upstreams = func() registrymap.Map {
		return registrymap.Map{testHost: {Registry: "other.example.com", Path: "hub"}}
	}
	pull(t, denied, "test/base:1")
	f.m.opts.Upstreams = nil
	if recs := f.records(); len(recs) < 3 || recs[len(recs)-1].Registry != testHost {
		t.Errorf("records with mirror.upstreams: %+v", recs)
	}
	d, blobs := imageDigests(t, local.img)
	resp, b := mustDo(t, denied, http.MethodHead, "/v2/test/base/manifests/1?ns="+testHost, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Docker-Content-Digest") != d.String() || len(b) != 0 {
		t.Errorf("HEAD manifest: %d %v", resp.StatusCode, resp.Header)
	}
	path := "/v2/test/base/blobs/" + blobs[0].String() + "?ns=" + testHost
	if resp, _ := mustDo(t, denied, http.MethodHead, path, nil); resp.StatusCode != http.StatusOK || resp.ContentLength <= 0 {
		t.Errorf("HEAD blob: %d, length %d", resp.StatusCode, resp.ContentLength)
	}
	if resp, b := mustDo(t, denied, http.MethodGet, path, http.Header{"Range": {"bytes=1-3"}}); resp.StatusCode != http.StatusPartialContent || len(b) != 3 {
		t.Errorf("range: %d, %d bytes", resp.StatusCode, len(b))
	}
	if resp, _ := mustDo(t, denied, http.MethodGet, "/v2/test/other/manifests/1?ns="+testHost, nil); resp.StatusCode != http.StatusForbidden {
		t.Errorf("an image that the host does not have: %d, want the policy to refuse it", resp.StatusCode)
	}

	open := httptestServer(t, f.m.BuilderHandler("b2", &policyRT{base: f.reg.transport()}, f.record))
	want, _ := remoteImg.Digest()
	if a, _ := pull(t, open, "test/other:1").Digest(); a != want {
		t.Errorf("the registry image: %s, want %s", a, want)
	}
	// A manifest of an unknown type does not go to the guest.
	local.badType = true
	f.reg.take()
	mustDo(t, open, http.MethodGet, "/v2/test/base/manifests/1?ns="+testHost, nil)
	if len(f.reg.take()) == 0 {
		t.Error("the guest got a manifest with a bad type")
	}
	local.badType = false

	// An ordinary sandbox does not see the images of the host.
	f.records()
	plain := httptestServer(t, f.m.SandboxHandler("s1", &policyRT{base: f.reg.transport(), deny: denyHost(testHost)}, f.record))
	if resp, _ := mustDo(t, plain, http.MethodGet, "/v2/test/base/manifests/1?ns="+testHost, nil); resp.StatusCode != http.StatusForbidden {
		t.Errorf("a sandbox that is not a builder got %d", resp.StatusCode)
	}
}
