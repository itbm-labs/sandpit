package sandbox

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/itbm-labs/sandpit/internal/templates"
)

const sharedSecret = "ghp-shared-secret-value-1"

// leakyTemplate puts a template in the store whose config has the value v.
func leakyTemplate(t *testing.T, te *testEnv, v string) string {
	t.Helper()
	lp, err := layout.FromPath(te.layout)
	if err != nil {
		t.Fatal(err)
	}
	img := testImage(t, map[string]string{templates.LabelAgentName: "shell", "note": "x " + v}, "")
	if err := lp.AppendImage(img, layout.WithAnnotations(map[string]string{"org.opencontainers.image.ref.name": "leaky"})); err != nil {
		t.Fatal(err)
	}
	ref := "oci-layout:" + te.layout + ":leaky"
	if _, err := te.tpl.Pull(context.Background(), ref, nil); err != nil {
		t.Fatal(err)
	}
	return ref
}

// brokenList is a secret store that cannot give its list.
type brokenList struct{ secrets.Store }

func (brokenList) List() ([]secrets.Entry, error) { return nil, errors.New("the keychain is locked") }

// lockedStore is a secret store that gives its list, but not the values:
// the real stores read the list from an index file.
type lockedStore struct {
	secrets.Store
	err error
}

func (s lockedStore) Get(string, string) ([]byte, error) { return nil, s.err }

// TestExportTemplateLocked checks that the export stops when the daemon
// cannot read a stored secret, and that a secret that is gone does not stop
// it.
func TestExportTemplateLocked(t *testing.T) {
	te := newTestEnv(t)
	ref := leakyTemplate(t, te, sharedSecret)
	if err := te.sec.Set(secrets.ScopeGlobal, "github", []byte(sharedSecret)); err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	te.mi.sec = lockedStore{te.sec, errors.New("the keychain is locked")}
	e := wantCode(t, te.m.ExportTemplate(context.Background(), ref, &b), CodeUnavailable)
	if b.Len() != 0 || !strings.Contains(e.Message, "github (global)") {
		t.Errorf("%d bytes, %q", b.Len(), e.Message)
	}
	te.mi.sec = lockedStore{te.sec, secrets.ErrNotFound}
	if err := te.m.ExportTemplate(context.Background(), ref, &b); err != nil {
		t.Errorf("a secret that is gone: %v", err)
	}
}

// TestExportTemplate checks the export and its secret scan: a secret of each
// scope stops it before the first byte.
func TestExportTemplate(t *testing.T) {
	te := newTestEnv(t)
	ref := leakyTemplate(t, te, sharedSecret)
	var b bytes.Buffer
	if err := te.m.ExportTemplate(context.Background(), ref, &b); err != nil || b.Len() == 0 {
		t.Fatalf("export: %d bytes, %v", b.Len(), err)
	}
	for _, scope := range []string{secrets.ScopeGlobal, "other-box"} {
		if err := te.sec.Set(scope, "github", []byte(sharedSecret+"\n")); err != nil {
			t.Fatal(err)
		}
		b.Reset()
		err := te.m.ExportTemplate(context.Background(), ref, &b)
		e := wantCode(t, err, CodeConflict)
		if b.Len() != 0 {
			t.Errorf("scope %s: %d bytes before the error", scope, b.Len())
		}
		if !strings.Contains(e.Message, "the image config") || !strings.Contains(e.Message, "secret value of github") ||
			strings.Contains(e.Message, sharedSecret) || !strings.Contains(e.Hint, "--secret") {
			t.Errorf("scope %s: %q (%q)", scope, e.Message, e.Hint)
		}
		if err := te.sec.Delete(scope, "github"); err != nil {
			t.Fatal(err)
		}
	}
	wantCode(t, te.m.ExportTemplate(context.Background(), "nothing:1", io.Discard), CodeNotFound)
	te.mi.sec = brokenList{te.sec}
	b.Reset()
	wantCode(t, te.m.ExportTemplate(context.Background(), ref, &b), CodeUnavailable)
	if b.Len() != 0 {
		t.Error("an export with no check")
	}
}

// TestPushTemplate checks the push of a template with its secret scan.
func TestPushTemplate(t *testing.T) {
	te := newTestEnv(t)
	ref := leakyTemplate(t, te, sharedSecret)
	deny := false
	reg := registry.New(registry.Logger(log.New(io.Discard, "", 0)))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if deny && r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "no", http.StatusForbidden)
			return
		}
		reg.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	dest := strings.TrimPrefix(srv.URL, "http://") + "/team/app"

	op, err := te.m.PushTemplate(context.Background(), ref, dest)
	if err != nil {
		t.Fatal(err)
	}
	if o := te.wait(op); o.State != OpSucceeded || o.Kind != OpTemplatePush || o.Target != dest+":latest" || o.Template == nil {
		t.Fatalf("push: %s %s %+v", o.State, o.Target, o.Err)
	}
	r, _ := name.ParseReference(dest)
	if _, err := remote.Head(r); err != nil {
		t.Errorf("the registry does not have the image: %v", err)
	}

	deny = true
	op, err = te.m.PushTemplate(context.Background(), ref, dest+":2")
	if err != nil {
		t.Fatal(err)
	}
	if o := te.wait(op); o.State != OpFailed || o.Err.Code != CodeForbidden || !strings.Contains(o.Err.Hint, "docker login") {
		t.Errorf("a push with no permission: %s %+v", o.State, o.Err)
	}
	deny = false
	if err := te.sec.Set(secrets.ScopeGlobal, "github", []byte(sharedSecret)); err != nil {
		t.Fatal(err)
	}
	op, err = te.m.PushTemplate(context.Background(), ref, dest+":3")
	if err != nil {
		t.Fatal(err)
	}
	if o := te.wait(op); o.State != OpFailed || o.Err.Code != CodeConflict {
		t.Errorf("a push of a secret: %s %+v", o.State, o.Err)
	}
	r, _ = name.ParseReference(dest + ":3")
	if _, err := remote.Head(r); err == nil {
		t.Error("the registry got an image with a secret")
	}
	_, err = te.m.PushTemplate(context.Background(), ref, "oci-layout:/tmp/x")
	wantCode(t, err, CodeInvalid)
	_, err = te.m.PushTemplate(context.Background(), "nothing:1", dest)
	wantCode(t, err, CodeNotFound)
}
