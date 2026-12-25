package services

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

func TestRuleForRecordKinds(t *testing.T) {
	// A network rule does not change these records, so the app refuses
	// them as the terminal dashboard does.
	for _, in := range []RecordRule{
		{Host: "example.com", Port: 53, PathType: string(api.PathTypeDns), Decision: "allow", Scope: "global"},
		{Host: "localhost", Port: 5432, PathType: string(api.PathTypeHostPort), Decision: "allow", Scope: "global"},
		{Host: "mcp.example.com", Port: 443, Kind: "mcp-call", Decision: "allow", Scope: "global"},
		{Host: "api.example.com", Port: 443, Kind: "credential-misuse", Decision: "allow", Scope: "global"},
		{Host: "api.example.com", Port: 443, Kind: strings.Repeat("k", 65), Decision: "allow", Scope: "global"},
		{Host: "api.example.com", Port: 443, PathType: "tls\u202e", Decision: "allow", Scope: "global"},
	} {
		if r, err := ruleForRecord(in); errCode(err) != CodeInvalid {
			t.Errorf("ruleForRecord(%+v) = %+v, %v; want invalid_argument", in, r, err)
		}
	}
	r, err := ruleForRecord(RecordRule{Host: "api.example.com", Port: 443, PathType: "tls", Kind: "network", Decision: "allow", Scope: "global"})
	if err != nil || len(r.Hosts) != 1 || r.Hosts[0] != "api.example.com:443" {
		t.Fatalf("ruleForRecord = %+v, %v", r, err)
	}

	// The JSON names are the names of the front end.
	var in RecordRule
	if err := json.Unmarshal([]byte(`{"host":"example.com","port":53,"path_type":"dns","kind":"network","decision":"allow","scope":"global"}`), &in); err != nil {
		t.Fatal(err)
	}
	if in.PathType != "dns" || in.Kind != "network" {
		t.Fatalf("RecordRule = %+v", in)
	}
	e := newEnv(t)
	if _, err := e.set.Network.RuleForRecord(context.Background(), in); errCode(err) != CodeInvalid {
		t.Fatalf("RuleForRecord(dns) = %v, want invalid_argument", err)
	}
}

func TestOrgPolicy(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	p, err := e.set.Network.OrgPolicy(ctx)
	if err != nil || p.State != api.OrgPolicyStateNone {
		t.Fatalf("OrgPolicy = %+v, %v; want the state none", p, err)
	}

	expires := time.Now().Add(72 * time.Hour).UTC()
	rules := []api.PolicyRule{
		{Kind: api.Network, Decision: api.RuleDecisionDeny, Hosts: []string{"pastebin.com"}},
		{Kind: api.Network, Decision: api.RuleDecisionAllow, Hosts: []string{"*.corp.example"}},
	}
	e.srv.SetOrgPolicy(api.OrgPolicy{
		State:         api.OrgPolicyStateActive,
		Name:          ptr("Acme\u202e engineering\x1b[31m"),
		Serial:        ptr(int64(42)),
		KeyId:         ptr("RWQ1"),
		Expires:       &expires,
		Mode:          ptr(api.OrgPolicyModeClosed),
		MaxPreset:     ptr(api.Balanced),
		Approvals:     ptr(api.OrgSwitchOff),
		DecisionHooks: ptr(2),
		Rules:         &rules,
		Constraints: &api.OrgConstraints{
			Helpers: &[]string{"vault", "", "aws\u2028"},
			Sinks:   &[]string{"siem"},
			Plugins: ptr(api.OrgSwitchOff),
		},
	})
	p, err = e.set.Network.OrgPolicy(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if p.State != api.OrgPolicyStateActive || *p.Name != "Acme  engineering [31m" || *p.Serial != 42 ||
		*p.Mode != api.OrgPolicyModeClosed || *p.MaxPreset != api.Balanced || *p.Approvals != api.OrgSwitchOff ||
		*p.DecisionHooks != 2 || p.Rules == nil || len(*p.Rules) != 2 {
		t.Fatalf("OrgPolicy = %+v", p)
	}
	if h := *p.Constraints.Helpers; len(h) != 2 || h[0] != "vault" || h[1] != "aws" {
		t.Fatalf("helpers = %q", h)
	}
	for _, r := range *p.Rules {
		if r.Locked == nil || !*r.Locked || r.Source != api.PolicyRuleSourceOrg {
			t.Fatalf("org rule = %+v", r)
		}
	}

	// The locked rules come first in the list of rules, and the daemon
	// refuses to remove them.
	list, err := e.set.Network.Rules(ctx, "", false)
	if err != nil || len(list) < 2 || list[0].Locked == nil || !*list[0].Locked {
		t.Fatalf("Rules = %+v, %v", list, err)
	}
	if err := e.set.Network.RemoveRule(ctx, list[0].Id); errCode(err) != CodeForbidden {
		t.Fatalf("RemoveRule(locked) = %v, want forbidden", err)
	}

	// A reload reads the new bundle.
	e.srv.SetOrgPolicyOnReload(api.OrgPolicy{State: api.OrgPolicyStateInvalid, Error: ptr("the signature is not valid\x00")})
	p, err = e.set.Network.ReloadOrgPolicy(ctx)
	if err != nil || p.State != api.OrgPolicyStateInvalid || *p.Error != "the signature is not valid" || e.srv.OrgPolicyReloads() != 1 {
		t.Fatalf("ReloadOrgPolicy = %+v, %v (reloads %d)", p, err, e.srv.OrgPolicyReloads())
	}
}

func TestCleanOrgPolicy(t *testing.T) {
	if p := cleanOrgPolicy(nil); p.State != api.OrgPolicyStateNone {
		t.Fatalf("cleanOrgPolicy(nil) = %+v", p)
	}
	many := make([]api.PolicyRule, maxOrgRules+5)
	items := make([]string, maxOrgList+5)
	for i := range items {
		items[i] = strings.Repeat("x", maxOrgItem+10)
	}
	in := &api.OrgPolicy{
		State: "active", Dir: strings.Repeat("d", 5000), Rules: &many, DecisionHooks: ptr(-1),
		Constraints: &api.OrgConstraints{KitsAllowed: &items, Docker: ptr(api.OrgSwitch(strings.Repeat("o", 100)))},
	}
	out := cleanOrgPolicy(in)
	if len(*out.Rules) != maxOrgRules || len(*out.Constraints.KitsAllowed) != maxOrgList || len(out.Dir) > maxPathText+3 ||
		*out.DecisionHooks != 0 || len(*out.Constraints.Docker) > maxOrgWord+3 {
		t.Fatalf("cleanOrgPolicy: %d rules, %d kits, dir %d bytes", len(*out.Rules), len(*out.Constraints.KitsAllowed), len(out.Dir))
	}
	for _, k := range *out.Constraints.KitsAllowed {
		if len(k) > maxOrgItem+3 {
			t.Fatalf("item has %d bytes", len(k))
		}
	}
	// The input stays as it was.
	if len(*in.Rules) != maxOrgRules+5 || len(items[0]) != maxOrgItem+10 || *in.DecisionHooks != -1 {
		t.Fatal("cleanOrgPolicy changed its input")
	}
}

func TestSinks(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	list, err := e.set.System.Sinks(ctx)
	if err != nil || list == nil || len(list) != 0 {
		t.Fatalf("Sinks = %#v, %v; want an empty list", list, err)
	}
	e.srv.SetEventSinks([]api.EventSink{
		{Name: "siem", Type: api.EventSinkTypeOtlp, Format: api.EventSinkFormatOcsf, State: api.EventSinkStateFailing, Locked: true,
			Protocol: ptr(api.EventSinkProtocolGRPC), LastError: ptr("dial tcp: refused\u202e\x1b"), Delivered: ptr(int64(5)), Dropped: ptr(int64(-2))},
		{Name: "audit", Type: api.EventSinkTypeJsonl, Format: api.EventSinkFormatSandpit, State: api.EventSinkStateOk, Types: &[]string{"policy.decision", "x\u0000"}},
	})
	list, err = e.set.System.Sinks(ctx)
	if err != nil || len(list) != 2 {
		t.Fatalf("Sinks = %+v, %v", list, err)
	}
	if s := list[0]; s.Name != "siem" || !s.Locked || *s.LastError != "dial tcp: refused" || *s.Dropped != 0 || *s.Delivered != 5 {
		t.Fatalf("sink = %+v", s)
	}
	if ty := *list[1].Types; len(ty) != 2 || ty[1] != "x" {
		t.Fatalf("types = %q", ty)
	}
}

func TestSinkCredential(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.srv.SetEventSinks([]api.EventSink{
		{Name: "siem", Type: api.EventSinkTypeOtlp, Format: api.EventSinkFormatOcsf, State: api.EventSinkStateOk},
		{Name: "audit", Type: api.EventSinkTypeJsonl, Format: api.EventSinkFormatSandpit, State: api.EventSinkStateOk},
	})
	const value = "Bearer s3cr3t-token-value"
	if err := e.set.System.SetSinkCredential(ctx, "siem", []SinkHeader{{Name: "Authorization", Value: value}, {Name: "X-Scope-OrgID", Value: "tenant-1"}}); err != nil {
		t.Fatal(err)
	}
	if got := e.srv.EventSinkCredential("siem"); got["Authorization"] != value || got["X-Scope-OrgID"] != "tenant-1" {
		t.Fatalf("credential = %d headers", len(got))
	}

	// Bad input never reaches the daemon, and no error has a value.
	bad := []struct {
		name    string
		headers []SinkHeader
	}{
		{"", []SinkHeader{{"Authorization", value}}},
		{"Siem", []SinkHeader{{"Authorization", value}}},
		{strings.Repeat("s", 33), []SinkHeader{{"Authorization", value}}},
		{"siem", nil},
		{"siem", []SinkHeader{{"", value}}},
		{"siem", []SinkHeader{{"-Auth", value}}},
		{"siem", []SinkHeader{{"Auth orization", value}}},
		{"siem", []SinkHeader{{"Host", value}}},
		{"siem", []SinkHeader{{"grpc-timeout", value}}},
		{"siem", []SinkHeader{{"x-data-bin", value}}},
		{"siem", []SinkHeader{{"Authorization", value}, {"authorization", value}}},
		{"siem", []SinkHeader{{"Authorization", ""}}},
		{"siem", []SinkHeader{{"Authorization", " " + value}}},
		{"siem", []SinkHeader{{"Authorization", value + "\n"}}},
		{"siem", []SinkHeader{{"Authorization", value + "é"}}},
		{"siem", []SinkHeader{{"Authorization", strings.Repeat("v", maxSinkHeaderValue+1)}}},
		{"siem", manyHeaders(MaxSinkHeaders + 1)},
		{"siem", []SinkHeader{{"A", strings.Repeat("v", 8000)}, {"B", strings.Repeat("v", 8000)}, {"C", strings.Repeat("v", 8000)}, {"D", strings.Repeat("v", 8000)}, {"E", strings.Repeat("v", 1000)}}},
	}
	for _, c := range bad {
		err := e.set.System.SetSinkCredential(ctx, c.name, c.headers)
		if errCode(err) != CodeInvalid {
			t.Errorf("SetSinkCredential(%q, %d headers) = %v; want invalid_argument", c.name, len(c.headers), err)
			continue
		}
		if strings.Contains(err.Error(), "s3cr3t") || strings.Contains(string(MarshalError(err)), "s3cr3t") {
			t.Errorf("the error has the value: %v", err)
		}
	}
	if got := e.srv.EventSinkCredential("siem"); got["Authorization"] != value {
		t.Fatal("a refused credential changed the credential of the daemon")
	}

	// The daemon refuses a sink that does not exist and a sink that does
	// not send headers.
	if err := e.set.System.SetSinkCredential(ctx, "nope", []SinkHeader{{"Authorization", value}}); errCode(err) != CodeNotFound || strings.Contains(err.Error(), "s3cr3t") {
		t.Fatalf("SetSinkCredential(nope) = %v, want not_found", err)
	}
	if err := e.set.System.SetSinkCredential(ctx, "audit", []SinkHeader{{"Authorization", value}}); errCode(err) != CodeInvalid || strings.Contains(err.Error(), "s3cr3t") {
		t.Fatalf("SetSinkCredential(jsonl) = %v, want invalid_argument", err)
	}

	// No method returns the value.
	list, err := e.set.System.Sinks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(list); strings.Contains(string(b), "s3cr3t") || strings.Contains(string(b), "Authorization") {
		t.Fatalf("Sinks has the credential: %s", b)
	}

	if err := e.set.System.RemoveSinkCredential(ctx, "siem"); err != nil {
		t.Fatal(err)
	}
	if got := e.srv.EventSinkCredential("siem"); len(got) != 0 {
		t.Fatalf("credential after remove = %d headers", len(got))
	}
	if err := e.set.System.RemoveSinkCredential(ctx, "Bad Name"); errCode(err) != CodeInvalid {
		t.Fatalf("RemoveSinkCredential(bad) = %v", err)
	}
}

func manyHeaders(n int) []SinkHeader {
	out := make([]SinkHeader, n)
	for i := range out {
		out[i] = SinkHeader{Name: "X-H" + strings.Repeat("a", i+1), Value: "v"}
	}
	return out
}

func TestScrubSinkError(t *testing.T) {
	// A daemon error that echoes a value loses the value.
	err := &Error{Code: CodeInvalid, Message: "bad header value Bearer s3cr3t-token"}
	for _, v := range []string{"tenant-1", "Bearer s3cr3t-token"} {
		err = AsError(scrub(err, v))
	}
	if strings.Contains(err.Error(), "s3cr3t") {
		t.Fatalf("scrub kept the value: %v", err)
	}
}

func TestPlugins(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	list, err := e.set.System.Plugins(ctx)
	if err != nil || list == nil || len(list) != 0 {
		t.Fatalf("Plugins = %#v, %v; want an empty list", list, err)
	}
	e.srv.SetDriverPlugins([]api.DriverPlugin{
		{Name: "firecracker", Path: "/opt/sandpit/plugins/firecracker\u202e", Sha256: strings.Repeat("a", 64), State: api.DriverPluginStateRunning,
			Kind: ptr("microvm"), Capabilities: &[]string{"snapshots", "gpu"}},
		{Name: "broken", Path: "/opt/sandpit/plugins/broken", Sha256: strings.Repeat("b", 64), State: api.DriverPluginStateFailed,
			Error: ptr("the SHA-256 does not match\x1b[0m")},
	})
	list, err = e.set.System.Plugins(ctx)
	if err != nil || len(list) != 2 {
		t.Fatalf("Plugins = %+v, %v", list, err)
	}
	if p := list[0]; p.Path != "/opt/sandpit/plugins/firecracker" || *p.Kind != "microvm" || len(*p.Capabilities) != 2 {
		t.Fatalf("plug-in = %+v", p)
	}
	if p := list[1]; p.State != api.DriverPluginStateFailed || *p.Error != "the SHA-256 does not match [0m" {
		t.Fatalf("plug-in = %+v", p)
	}
}

func TestSecretHelpers(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.srv.SetSecretHelpers(
		api.SecretHelper{Name: "vault", Path: "/usr/local/bin/sandpit-credential-vault", Version: ptr("1.2.0\u202e")},
		api.SecretHelper{Name: "1password", Path: "/usr/bin/sandpit-credential-1password"},
	)
	e.srv.SetSecretHelperKeys("vault",
		api.SecretHelperKey{Key: "secret/data/stripe#key", Description: ptr("Stripe\x1b key")},
		api.SecretHelperKey{Key: "secret/data/github#token"},
	)
	hs, err := e.set.Secret.Helpers(ctx)
	if err != nil || len(hs) != 2 || hs[0].Name != "vault" || *hs[0].Version != "1.2.0" {
		t.Fatalf("Helpers = %+v, %v", hs, err)
	}
	keys, err := e.set.Secret.HelperKeys(ctx, "vault")
	if err != nil || len(keys.Keys) != 2 || keys.More != 0 || *keys.Keys[0].Description != "Stripe  key" {
		t.Fatalf("HelperKeys = %+v, %v", keys, err)
	}
	if _, err := e.set.Secret.HelperKeys(ctx, "Vault;rm"); errCode(err) != CodeInvalid {
		t.Fatalf("HelperKeys(bad) = %v", err)
	}
	if _, err := e.set.Secret.HelperKeys(ctx, "pass"); errCode(err) != CodeNotFound {
		t.Fatalf("HelperKeys(unknown) = %v", err)
	}

	// A service secret gets its value from the helper.
	const key = "secret/data/github#token"
	sec, err := e.set.Secret.UseHelper(ctx, "global", "github", api.SecretHelperRef{Helper: "vault", Key: key, CacheSeconds: ptr(300)})
	if err != nil || sec.Helper == nil || *sec.Helper != "vault" || sec.Store == nil || *sec.Store != "helper:vault" {
		t.Fatalf("UseHelper = %+v, %v", sec, err)
	}
	ref, ok := e.srv.SecretHelperRef("global", "github")
	if !ok || ref.Key != key || ref.CacheSeconds == nil || *ref.CacheSeconds != 300 {
		t.Fatalf("helper reference = %+v, %v", ref, ok)
	}

	// Bad references never reach the daemon, and no error has the key.
	for _, r := range []api.SecretHelperRef{
		{Helper: "", Key: key},
		{Helper: "-vault", Key: key},
		{Helper: "Vault", Key: key},
		{Helper: strings.Repeat("v", 33), Key: key},
		{Helper: "vault", Key: ""},
		{Helper: "vault", Key: key + "\n"},
		{Helper: "vault", Key: key + "\u202e"},
		{Helper: "vault", Key: strings.Repeat("k", maxHelperKey+1)},
		{Helper: "vault", Key: key, CacheSeconds: ptr(5)},
		{Helper: "vault", Key: key, CacheSeconds: ptr(86401)},
		{Helper: "vault", Key: key, CacheSeconds: ptr(-1)},
	} {
		_, err := e.set.Secret.UseHelper(ctx, "global", "openai", r)
		if errCode(err) != CodeInvalid || strings.Contains(err.Error(), "github#token") {
			t.Errorf("UseHelper(%q, cache %v) = %v; want invalid_argument", r.Helper, r.CacheSeconds, err)
		}
	}
	if _, err := e.set.Secret.UseHelper(ctx, "global", "nope", api.SecretHelperRef{Helper: "vault", Key: key}); errCode(err) != CodeInvalid || strings.Contains(err.Error(), "github#token") {
		t.Fatalf("UseHelper(no secret) = %v", err)
	}
	if _, err := e.set.Secret.UseHelper(ctx, "global", "openai", api.SecretHelperRef{Helper: "pass", Key: key}); errCode(err) != CodeNotFound {
		t.Fatalf("UseHelper(unknown helper) = %v", err)
	}

	// The organisation policy can limit the helpers.
	e.srv.SetOrgPolicy(api.OrgPolicy{State: api.OrgPolicyStateActive, Constraints: &api.OrgConstraints{Helpers: &[]string{"vault"}}})
	if hs, err := e.set.Secret.Helpers(ctx); err != nil || len(hs) != 1 || hs[0].Name != "vault" {
		t.Fatalf("Helpers with the org policy = %+v, %v", hs, err)
	}
	if _, err := e.set.Secret.UseHelper(ctx, "global", "openai", api.SecretHelperRef{Helper: "1password", Key: "op://x/y/z"}); errCode(err) != CodeForbidden {
		t.Fatalf("UseHelper(not allowed) = %v, want forbidden", err)
	}
}

func TestSetCustomHelper(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.srv.SetSecretHelpers(api.SecretHelper{Name: "vault", Path: "/usr/local/bin/sandpit-credential-vault"})
	spec := api.CustomSecretSpec{Hosts: &[]string{"api.stripe.com"}, Env: &[]string{"STRIPE_API_KEY"}}
	ref := api.SecretHelperRef{Helper: "vault", Key: "secret/data/stripe#key"}
	sec, err := e.set.Secret.SetCustomHelper(ctx, "global", "stripe", spec, ref)
	if err != nil || sec.Kind != api.SecretKindCustom || sec.Helper == nil || *sec.Helper != "vault" {
		t.Fatalf("SetCustomHelper = %+v, %v", sec, err)
	}
	if r, ok := e.srv.SecretHelperRef("global", "stripe"); !ok || r.Key != ref.Key {
		t.Fatalf("helper reference = %+v, %v", r, ok)
	}

	// A secret that exists stays as it is.
	if _, err := e.set.Secret.SetCustom(ctx, "global", "linear", "lin_value_1234", api.CustomSecretSpec{Hosts: &[]string{"api.linear.app"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.set.Secret.SetCustomHelper(ctx, "global", "linear", api.CustomSecretSpec{Hosts: &[]string{"api.linear.app"}}, ref); errCode(err) != CodeConflict {
		t.Fatalf("SetCustomHelper(exists) = %v, want conflict", err)
	}
	if _, err := e.set.Secret.SetCustomHelper(ctx, "global", "stripe", spec, ref); errCode(err) != CodeConflict {
		t.Fatalf("SetCustomHelper(again) = %v, want conflict", err)
	}

	// An unknown helper adds no secret.
	if _, err := e.set.Secret.SetCustomHelper(ctx, "global", "mailgun", api.CustomSecretSpec{Hosts: &[]string{"api.mailgun.net"}}, api.SecretHelperRef{Helper: "pass", Key: "k"}); errCode(err) != CodeNotFound {
		t.Fatalf("SetCustomHelper(unknown helper) = %v, want not_found", err)
	}
	// A helper that the organisation policy does not allow fails after
	// the app adds the secret, so the app removes it again.
	e.srv.SetSecretHelpers(api.SecretHelper{Name: "vault", Path: "/v"}, api.SecretHelper{Name: "aws", Path: "/a"})
	e.srv.SetOrgPolicy(api.OrgPolicy{State: api.OrgPolicyStateActive, Constraints: &api.OrgConstraints{Helpers: &[]string{"vault"}}})
	_, err = e.set.Secret.SetCustomHelper(ctx, "global", "mailgun", api.CustomSecretSpec{Hosts: &[]string{"api.mailgun.net"}}, api.SecretHelperRef{Helper: "aws", Key: "prod/mailgun"})
	if err == nil {
		t.Fatal("SetCustomHelper(not allowed) did not fail")
	}
	list, err := e.set.Secret.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range list {
		if s.Name == "mailgun" {
			t.Fatalf("the failed custom secret stays: %+v", s)
		}
	}
	// When the link to the helper fails, the app removes the new secret,
	// and the error has neither the key nor the random value.
	refuse := &refuseHelper{base: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", e.srv.Socket)
	}}}
	c, err := client.New(e.srv.Host(), client.WithHTTPClient(&http.Client{Transport: refuse}))
	if err != nil {
		t.Fatal(err)
	}
	svc := &SecretService{d: &Deps{Client: c}}
	_, err = svc.SetCustomHelper(ctx, "global", "postmark", api.CustomSecretSpec{Hosts: &[]string{"api.postmarkapp.com"}}, api.SecretHelperRef{Helper: "vault", Key: "secret/data/postmark#key"})
	if errCode(err) != CodeConflict || strings.Contains(err.Error(), "postmark#key") || refuse.placeholder == "" || strings.Contains(err.Error(), refuse.placeholder) ||
		AsError(err).Message != helperRefused {
		t.Fatalf("SetCustomHelper(refused) = %v", err)
	}
	list, err = e.set.Secret.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range list {
		if s.Name == "postmark" {
			t.Fatalf("the refused custom secret stays: %+v", s)
		}
	}
	// UseHelper also replaces an error that has the key.
	if _, err := e.set.Secret.SetCustom(ctx, "global", "postmark", "pm_value_1234", api.CustomSecretSpec{Hosts: &[]string{"api.postmarkapp.com"}}); err != nil {
		t.Fatal(err)
	}
	_, err = svc.UseHelper(ctx, "global", "postmark", api.SecretHelperRef{Helper: "vault", Key: "secret/data/postmark#key"})
	if errCode(err) != CodeConflict || strings.Contains(err.Error(), "postmark#key") || AsError(err).Message != helperRefused {
		t.Fatalf("UseHelper(refused) = %v", err)
	}
	if err := e.set.Secret.Remove(ctx, "global", "postmark"); err != nil {
		t.Fatal(err)
	}

	// Bad input never reaches the daemon.
	if _, err := e.set.Secret.SetCustomHelper(ctx, "", "x", spec, ref); errCode(err) != CodeInvalid {
		t.Fatalf("SetCustomHelper(no scope) = %v", err)
	}
	if _, err := e.set.Secret.SetCustomHelper(ctx, "global", "x", spec, api.SecretHelperRef{Helper: "vault"}); errCode(err) != CodeInvalid {
		t.Fatalf("SetCustomHelper(no key) = %v", err)
	}
}

func TestCleanHelperKeys(t *testing.T) {
	list := []api.SecretHelperKey{{Key: "good"}, {Key: "bad\u202e"}, {Key: ""}}
	for range MaxHelperKeys + 10 {
		list = append(list, api.SecretHelperKey{Key: "k", Description: ptr("d")})
	}
	out := cleanHelperKeys(list)
	if len(out.Keys) != MaxHelperKeys || out.Keys[0].Key != "good" || out.More != len(list)-MaxHelperKeys {
		t.Fatalf("cleanHelperKeys: %d keys, more %d, of %d", len(out.Keys), out.More, len(list))
	}
	big := []api.SecretHelperKey{}
	for range 400 {
		big = append(big, api.SecretHelperKey{Key: strings.Repeat("k", maxHelperKey)})
	}
	out = cleanHelperKeys(big)
	if n := len(out.Keys) * maxHelperKey; n > maxHelperKeyText || len(out.Keys)+out.More != len(big) {
		t.Fatalf("cleanHelperKeys: %d keys of %d bytes, more %d", len(out.Keys), maxHelperKey, out.More)
	}
	if hs := cleanHelpers([]api.SecretHelper{{Name: "ok"}, {Name: "Bad"}, {Name: ""}}); len(hs) != 1 {
		t.Fatalf("cleanHelpers = %+v", hs)
	}
	bad := ptr("the group can write to the folder\x1b[2J" + strings.Repeat("x", 2*maxErrorText))
	if hs := cleanHelpers([]api.SecretHelper{{Name: "ok", Problem: bad}}); hs[0].Problem == nil || strings.Contains(*hs[0].Problem, "\x1b") || len(*hs[0].Problem) > maxErrorText+8 {
		t.Fatalf("cleanHelpers = %+v", hs)
	}
}

// refuseHelper is an HTTP transport to the fake daemon that refuses each
// PUT of a helper reference. Its error repeats the key and the value of
// the custom secret, as a daemon with a bug could do.
type refuseHelper struct {
	base        http.RoundTripper
	placeholder string
}

func (r *refuseHelper) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodPut && strings.HasPrefix(req.URL.Path, "/v1/secrets/") && !strings.HasSuffix(req.URL.Path, "/helper") && req.Body != nil {
		b, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		var body struct {
			Value string `json:"value"`
		}
		if json.Unmarshal(b, &body) == nil {
			r.placeholder = body.Value
		}
		req.Body = io.NopCloser(strings.NewReader(string(b)))
	}
	if req.Method == http.MethodPut && strings.HasSuffix(req.URL.Path, "/helper") {
		msg := `{"code":"conflict","message":"the helper needs a login for secret/data/postmark#key and ` + r.placeholder + `"}`
		return &http.Response{StatusCode: http.StatusConflict, Header: http.Header{"Content-Type": {"application/json"}},
			Body: io.NopCloser(strings.NewReader(msg)), Request: req}, nil
	}
	return r.base.RoundTrip(req)
}
