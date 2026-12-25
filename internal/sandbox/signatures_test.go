package sandbox

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/docker/sandbox-kit-spec/v3/spec"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"golang.org/x/crypto/ssh"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/orgpolicy"
	"github.com/itbm-labs/sandpit/internal/signing"
	"github.com/itbm-labs/sandpit/internal/signing/imagesig"
)

// signKey is a key pair for signature rules.
type signKey struct {
	priv ed25519.PrivateKey
	// line is the SSH public key, and id its fingerprint.
	line, id string
}

func newSignKey(t *testing.T) signKey {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	p, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return signKey{priv: priv, line: string(ssh.MarshalAuthorizedKey(p)), id: ssh.FingerprintSHA256(p)}
}

// pushImage pushes img as ref, and returns its digest reference.
func pushImage(t *testing.T, ref string, img v1.Image) name.Digest {
	t.Helper()
	r, err := name.ParseReference(ref)
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.Write(r, img); err != nil {
		t.Fatal(err)
	}
	h, err := img.Digest()
	if err != nil {
		t.Fatal(err)
	}
	return r.Context().Digest(h.String())
}

func (k signKey) sign(t *testing.T, d name.Digest) {
	t.Helper()
	s, err := signing.Sign(k.priv, d.Context().Name(), d.DigestStr())
	if err != nil {
		t.Fatal(err)
	}
	if err := imagesig.Push(context.Background(), d, *s); err != nil {
		t.Fatal(err)
	}
}

// TestSignatureRules pulls a template and a kit of a registry with rules of the
// settings and of the organisation.
func TestSignatureRules(t *testing.T) {
	var org orgLimits
	te := newTestEnv(t, withOrg(&org))
	srv := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	t.Cleanup(srv.Close)
	host := strings.TrimPrefix(srv.URL, "http://")
	tpl, kit := host+"/acme/tools:1", host+"/acme/kit:1"
	td := pushImage(t, tpl, testImage(t, nil, "/work"))
	kd := pushImage(t, kit, mutate.Annotations(testImage(t, nil, "/work"), map[string]string{spec.AnnotationDescriptor: testKitDescriptor(t, "Signed kit")}).(v1.Image))
	user, orgKey := newSignKey(t), newSignKey(t)
	rule := func(k signKey) []signing.Rule {
		return []signing.Rule{{Images: []string{host + "/acme/**"}, Keys: []string{k.line}}}
	}

	// With no rule, the pull needs no signature.
	te.mustOp(te.m.PullTemplate(bg, tpl))

	// The rule also counts for the template that is on the host.
	te.setSettings(func(s *config.Settings) { s.Signatures = rule(user) })
	e := te.wantFailed(opOf(te.m.Create(bg, CreateRequest{Agent: "shell", Template: tpl, Mode: ModeMountless})), CodeForbidden, "")
	if !strings.Contains(e.Hint, "sandpit template pull "+tpl) {
		t.Errorf("hint %q", e.Hint)
	}
	te.wantFailed(opOf(te.m.PullTemplate(bg, tpl)), CodeForbidden, "")
	te.wantFailed(opOf(te.m.PullKit(bg, kit)), CodeForbidden, "")
	if n := len(te.m.Kits()); n != 0 {
		t.Errorf("the store has %d kits after a refused pull", n)
	}

	user.sign(t, td)
	user.sign(t, kd)
	if op := te.mustOp(te.m.PullTemplate(bg, tpl)); !slices.Equal(op.Template.SignedBy, []string{user.id}) {
		t.Errorf("the template is signed by %v, want %s", op.Template.SignedBy, user.id)
	}
	te.mustOp(te.m.PullKit(bg, kit))
	if k := te.m.Kits(); len(k) != 1 || !slices.Equal(k[0].SignedBy, []string{user.id}) {
		t.Errorf("kits %+v, want one that %s signed", k, user.id)
	}
	te.create(CreateRequest{Agent: "shell", Template: tpl, Mode: ModeMountless})

	// The rule of the organisation adds to the rule of the user.
	org.set(&orgpolicy.Constraints{Signatures: rule(orgKey)})
	te.wantFailed(opOf(te.m.Create(bg, CreateRequest{Agent: "shell", Name: "second", Template: tpl, Mode: ModeMountless})), CodeForbidden, "")
	te.wantFailed(opOf(te.m.PullTemplate(bg, tpl)), CodeForbidden, "")
	orgKey.sign(t, td)
	op := te.mustOp(te.m.PullTemplate(bg, tpl))
	if got := op.Template.SignedBy; len(got) != 2 || !slices.Contains(got, orgKey.id) {
		t.Errorf("the template is signed by %v, want two keys", got)
	}
	te.create(CreateRequest{Agent: "shell", Name: "second", Template: tpl, Mode: ModeMountless})
}

// TestSignatureRulesOfBase checks that a rule for a base image counts for the
// agent templates that the daemon makes on it.
func TestSignatureRulesOfBase(t *testing.T) {
	oe := newOfficialEnv(t)
	key := newSignKey(t)
	project := strings.Replace(oe.base, "sandpit/base:1", "project/dev:2", 1)
	pd := pushImage(t, project, testImage(t, map[string]string{"version": "project"}, "/"))
	r, err := name.ParseReference(oe.base)
	if err != nil {
		t.Fatal(err)
	}
	img, err := remote.Image(r)
	if err != nil {
		t.Fatal(err)
	}
	bd := pushImage(t, oe.base, img)
	create := func(sandbox, image string) (*Operation, error) {
		return oe.m.Create(bg, CreateRequest{Agent: "kiro", Name: sandbox, Mode: ModeMountless, BaseImage: image})
	}

	// The template of the first create is there before the rule.
	oe.mustOp(create("before", ""))
	oe.setSettings(func(s *config.Settings) {
		s.Signatures = []signing.Rule{{Images: []string{strings.TrimSuffix(oe.base, "sandpit/base:1") + "**"}, Keys: []string{key.line}}}
	})
	for sandbox, image := range map[string]string{"settings": "", "project": project} {
		e := oe.wantFailed(opOf(create(sandbox, image)), CodeForbidden, "")
		if !strings.Contains(e.Message, "signature") {
			t.Errorf("%s: %q", sandbox, e.Message)
		}
	}
	if _, err := oe.tpl.Get(project); err == nil {
		t.Error("the store has the base image with no signature")
	}
	// The next create looks for the signature again.
	key.sign(t, bd)
	key.sign(t, pd)
	oe.mustOp(create("settings", ""))
	oe.mustOp(create("project", project))
	// The store keeps the result.
	oe.down.Store(http.StatusServiceUnavailable)
	oe.mustOp(create("settings-2", ""))
	oe.mustOp(create("project-2", project))
	oe.down.Store(0)
	// A newer base image with no signature does not replace the signed one.
	oe.push("new")
	oe.wantFailed(opOf(oe.m.PullTemplate(bg, oe.cur)), CodeForbidden, "")
	oe.mustOp(create("settings-3", ""))
}
