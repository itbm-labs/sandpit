package cli

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"io"
	"log"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"golang.org/x/crypto/ssh"

	"github.com/itbm-labs/sandpit/internal/signing"
	"github.com/itbm-labs/sandpit/internal/signing/imagesig"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// TestKitPush builds a kit folder, and pushes and signs the kit. Then it pushes
// the layout of a build.
func TestKitPush(t *testing.T) {
	h := newHarness(t)
	kitBuildSetup(t, h)
	srv := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	t.Cleanup(srv.Close)
	host := strings.TrimPrefix(srv.URL, "http://")
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.wd, "key"), pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
	line, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}

	// The fake daemon keeps no import, so it needs the kits of the builds.
	h.srv.AddKit(api.Kit{Ref: host + "/acme/hello:1"})
	h.srv.AddKit(api.Kit{Ref: "docker.io/library/hello:1"})
	h.mustRun(0, "--format", "json", "kit", "push", "--key", "key", "./hello", host+"/acme/hello:1")
	var got pushedKit
	if err := json.Unmarshal(h.stdout.Bytes(), &got); err != nil || got.Ref != host+"/acme/hello:1" || got.SignedBy != ssh.FingerprintSHA256(line) {
		t.Fatalf("push: %v, %s", err, h.out())
	}
	// The verifier of the daemon accepts the signature.
	ref, err := name.ParseReference(got.Ref)
	if err != nil {
		t.Fatal(err)
	}
	needs := signing.Needs([]signing.Rule{{Images: []string{host + "/acme/**"}, Keys: []string{string(ssh.MarshalAuthorizedKey(line))}}}, got.Ref)
	if by, err := imagesig.Check(context.Background(), ref, got.Digest, needs); err != nil || !slices.Equal(by, []string{got.SignedBy}) {
		t.Errorf("signed by %v, %v", by, err)
	}

	h.mustRun(0, "kit", "build", "-t", "hello:1", "--layout", "out", "./hello")
	h.mustRun(0, "-q", "kit", "push", "oci-layout:out", host+"/acme/copy:2")
	if h.out() != host+"/acme/copy:2@"+got.Digest+"\n" {
		t.Errorf("push of a layout: %q, want the digest %s", h.out(), got.Digest)
	}

	// An image that is no kit, and bad values, give an error before a build.
	img, err := random.Image(64, 1)
	if err != nil {
		t.Fatal(err)
	}
	lp, err := layout.Write(filepath.Join(h.wd, "plain"), empty.Index)
	if err != nil {
		t.Fatal(err)
	}
	if err := lp.AppendImage(img); err != nil {
		t.Fatal(err)
	}
	creates := builderSandboxes(h)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"oci-layout:plain", host + "/acme/x:1"}, "it is not a kit"},
		{[]string{"oci-layout:none", host + "/acme/x:1"}, "not a valid OCI layout"},
		{[]string{"./hello", "sandpit.invalid/kit/x:1"}, "no registry has this name"},
		{[]string{"./hello", host + "/acme/x@" + got.Digest}, "must not have a digest"},
		{[]string{"--key", "hello/hello.yaml", "./hello", host + "/acme/x:1"}, "cannot read the private key"},
	} {
		if code := h.run(append([]string{"kit", "push"}, tc.args...)...); code == 0 || !strings.Contains(h.errs(), tc.want) {
			t.Errorf("%q: exit %d, stderr %q, want %q", tc.args, code, h.errs(), tc.want)
		}
	}
	if n := builderSandboxes(h) - creates; n != 0 {
		t.Errorf("the checks made %d builder sandboxes", n)
	}
}
