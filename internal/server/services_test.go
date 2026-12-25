package server

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/secrets"
)

// TestServicesAvailable checks the available field of GET /v1/services.
// Change the list only in the change that adds support for a service.
func TestServicesAvailable(t *testing.T) {
	h := newHarness(t)
	resp, body := h.do("GET", "/v1/services", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d; body %s", resp.StatusCode, body)
	}
	var list []map[string]any
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	var avail []string
	for _, s := range list {
		name, _ := s["name"].(string)
		a, ok := s["available"].(bool)
		if !ok {
			t.Errorf("%s: available is %v, want a boolean", name, s["available"])
			continue
		}
		svc, found := credentials.LookupService(name)
		if !found || svc.Available() != a {
			t.Errorf("%s: available %v, want %v", name, a, svc.Available())
		}
		if a {
			avail = append(avail, name)
		}
	}
	want := []string{"anthropic", "aws", "copilot", "cursor", "factory", "github", "google", "groq", "kiro", "mistral", "openai", "openrouter", "xai"}
	if !slices.Equal(avail, want) {
		t.Errorf("available services %v, want %v", avail, want)
	}
}

// awsKey is a test aws value in the credential_process format.
const awsKey = `{"Version":1,"AccessKeyId":"AKIAREALREALREAL1234","SecretAccessKey":"realSECRETrealSECRETrealSECRET/realSECR","AccountId":"123456789012"}`

// TestPutAWSSecret checks that the aws secret must be a complete key, and
// that the daemon stores its canonical form.
func TestPutAWSSecret(t *testing.T) {
	h := newHarness(t)
	var s map[string]any
	h.expect(http.StatusOK, "PUT", "/v1/secrets/global/aws", map[string]any{"value": "\n" + awsKey + "\n"}, &s)
	if s["kind"] != "service" || s["name"] != "aws" {
		t.Errorf("secret %v", s)
	}
	v, err := h.sec.Get(secrets.ScopeGlobal, "aws")
	if err != nil {
		t.Fatal(err)
	}
	key, err := credentials.ParseAWSSecret(v)
	if err != nil || key.AccessKeyID != "AKIAREALREALREAL1234" || strings.Contains(string(v), "AccountId") {
		t.Errorf("stored value: parse error %v, canonical %v", err, !strings.Contains(string(v), "AccountId"))
	}
	for _, bad := range []string{
		"AKIAREALREALREAL1234",
		`{"Version":1,"AccessKeyId":"AKIAREALREALREAL1234"}`,
		`{"Version":2,"AccessKeyId":"AKIAREALREALREAL1234","SecretAccessKey":"realSECRETrealSECRETrealSECRET/realSECR"}`,
	} {
		e := h.expectError(http.StatusBadRequest, "invalid_argument", "PUT", "/v1/secrets/global/aws", map[string]any{"value": bad})
		if strings.Contains(e.Message, "AKIAREAL") || strings.Contains(e.Message, "realSECRET") || e.Hint == nil || *e.Hint == "" {
			t.Errorf("error %+v", e)
		}
	}
	if v2, _ := h.sec.Get(secrets.ScopeGlobal, "aws"); string(v2) != string(v) {
		t.Error("a refused value changed the stored value")
	}
}

// TestBoundAvailable checks the policy check with no sandbox: an available
// service with a global secret binds its hosts.
func TestBoundAvailable(t *testing.T) {
	h := newHarness(t)
	for name, v := range map[string]string{"anthropic": "sk-ant-api03-REALREALREAL", "aws": awsKey} {
		if err := h.sec.Set(secrets.ScopeGlobal, name, []byte(v)); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	for host, want := range map[string]bool{
		"api.anthropic.com":                       true,
		"bedrock-runtime.us-east-1.amazonaws.com": true,
		// The control plane of Bedrock is not bound.
		"bedrock.us-east-1.amazonaws.com": false,
		"example.com":                     false,
	} {
		if got := h.srv.bound(ctx, "", host); got != want {
			t.Errorf("bound(%s) = %v, want %v", host, got, want)
		}
	}
}
