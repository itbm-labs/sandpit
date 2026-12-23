package client

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// TestRemoteShapes checks the requests of the remote access calls.
func TestRemoteShapes(t *testing.T) {
	now := time.Unix(1700000000, 0).UTC()
	bundle := api.TLSClientBundle{
		Format: api.TLSClientBundleFormatV1, Name: "laptop", Host: "build.example:7443",
		CaPem: "ca", CertPem: "cert", KeyPem: "-----BEGIN PRIVATE KEY-----", NotAfter: now,
		Token: api.TokenCreated{Token: api.Token{Id: "t1", Name: "laptop", Scope: api.TokenScopeRun, CreatedAt: now}, Value: testTokenValue},
	}
	runShapes(t, []shapeCase{
		{
			name: "RemoteAccess", method: http.MethodGet, path: "/v1/system/remote",
			call:   func(ctx context.Context, c *Client) (any, error) { return c.RemoteAccess(ctx) },
			status: http.StatusOK,
			answer: api.RemoteAccess{Ssh: api.RemoteSSHAccess{Enabled: true, Socket: ptr("/run/sandpit/remote.sock")}, Tls: api.RemoteTLSAccess{Enabled: true, Listen: ptr(":7443")}},
			check: func(t *testing.T, v any) {
				if got := decodeAs[api.RemoteAccess](t, v); !got.Ssh.Enabled || got.Tls.Listen == nil || *got.Tls.Listen != ":7443" {
					t.Errorf("remote access %+v", got)
				}
			},
		},
		{
			name: "CreateTLSClient", method: http.MethodPost, path: "/v1/system/remote/tls-clients",
			contentType: "application/json",
			body:        `{"name":"laptop","scope":"read","expires_in":86400}`,
			call: func(ctx context.Context, c *Client) (any, error) {
				return c.CreateTLSClient(ctx, api.TLSClientCreate{Name: "laptop", Scope: api.TokenScopeRead, ExpiresIn: ptr(int64(86400))})
			},
			status: http.StatusCreated, answer: bundle,
			check: func(t *testing.T, v any) {
				if got := decodeAs[api.TLSClientBundle](t, v); got.KeyPem != bundle.KeyPem || got.Token.Value != testTokenValue {
					t.Errorf("bundle %+v", got)
				}
			},
		},
	})
}

// TestCreateTLSClientConflict checks the error when the daemon cannot
// sign, and that a wrong answer does not show the private key.
func TestCreateTLSClientConflict(t *testing.T) {
	var status atomic.Int32
	status.Store(http.StatusConflict)
	c, _ := newShapeClient(t, func(w http.ResponseWriter, _ *http.Request) {
		if st := int(status.Load()); st == http.StatusConflict {
			writeTestJSON(w, st, api.Error{Code: CodeConflict, Message: "the settings give your own client CA"})
			return
		}
		writeTestJSON(w, http.StatusOK, api.TLSClientBundle{KeyPem: "-----BEGIN PRIVATE KEY----- secret"})
	})
	ctx := context.Background()
	_, err := c.CreateTLSClient(ctx, api.TLSClientCreate{Name: "laptop", Scope: api.TokenScopeRun})
	if !IsConflict(err) {
		t.Fatalf("error %v, want a conflict", err)
	}
	status.Store(http.StatusOK)
	_, err = c.CreateTLSClient(ctx, api.TLSClientCreate{Name: "laptop", Scope: api.TokenScopeRun})
	if err == nil || strings.Contains(err.Error(), "PRIVATE KEY") {
		t.Errorf("error %v, want one without the key", err)
	}
}
