package services

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// FuzzSinkHeaders checks the credential headers of a sink. The input is
// a list of headers: "\x1f" separates the headers, and "\x1e" separates a
// name from its value. A refused credential gives one of the fixed
// messages, which can name a header but never hold a value. An accepted
// credential follows the rules of the daemon.
func FuzzSinkHeaders(f *testing.F) {
	f.Add("Authorization\x1eBearer abc")
	f.Add("Authorization\x1eBearer abc\x1fX-Scope-OrgID\x1etenant-1")
	f.Add("Host\x1esecret-value")
	f.Add("authorization\x1ea\x1fAuthorization\x1eb")
	f.Add("x-data-bin\x1evalue1234")
	f.Add("Auth\x1e value with space ")
	f.Add("Auth\x1evalue\nline")
	f.Add("\x1esecret-value")
	f.Add(strings.Repeat("H\x1ev\x1f", 20))
	f.Fuzz(func(t *testing.T, data string) {
		var headers []SinkHeader
		if data != "" {
			for _, line := range strings.Split(data, "\x1f") {
				name, value, _ := strings.Cut(line, "\x1e")
				headers = append(headers, SinkHeader{Name: name, Value: value})
			}
		}
		out, err := checkSinkHeaders(headers)
		if err != nil {
			msg := AsError(err).Message
			if !sinkHeaderMessage(msg, len(headers), headers) {
				t.Fatalf("checkSinkHeaders gave a message that is not fixed: %q", msg)
			}
			return
		}
		if len(out) != len(headers) || len(out) > MaxSinkHeaders {
			t.Fatalf("%d headers in, %d out", len(headers), len(out))
		}
		total := 0
		seen := map[string]bool{}
		for name, value := range out {
			lower := strings.ToLower(name)
			if !validSinkHeaderName(name) || !validSinkHeaderValue(value) || seen[lower] || sinkReservedHeaders[lower] ||
				strings.HasPrefix(lower, "grpc-") || strings.HasSuffix(lower, "-bin") {
				t.Fatalf("checkSinkHeaders accepted the header %q", name)
			}
			seen[lower] = true
			total += len(name) + len(value)
		}
		if total > maxSinkHeaderTotal {
			t.Fatalf("checkSinkHeaders accepted %d bytes", total)
		}
	})
}

// sinkHeaderMessage tells if msg is a fixed message of checkSinkHeaders
// for n headers, with a header name where the message names one.
func sinkHeaderMessage(msg string, n int, headers []SinkHeader) bool {
	fixed := []string{
		fmt.Sprintf("the credential has %d headers; the limit is %d", n, MaxSinkHeaders),
		fmt.Sprintf("a header name is not valid; use 1 to %d letters, digits, \"-\", \"_\" and \".\", which start with a letter or a digit", maxSinkHeaderName),
		fmt.Sprintf("the credential headers have more than %d bytes", maxSinkHeaderTotal),
	}
	if slices.Contains(fixed, msg) {
		return true
	}
	for _, h := range headers {
		if !validSinkHeaderName(h.Name) {
			continue
		}
		for _, m := range []string{
			fmt.Sprintf("the header %s is not allowed in a credential; the sink sets it itself, or gRPC does not allow it", h.Name),
			fmt.Sprintf("the header %s is in the credential more than once; header names do not use case", h.Name),
			fmt.Sprintf("the value of the header %s is not valid; use 1 to %d printable ASCII characters, with no space at the start or at the end", h.Name, maxSinkHeaderValue),
		} {
			if msg == m {
				return true
			}
		}
	}
	return false
}

// FuzzOrgSinkText reads the organisation policy, the event sinks, the
// driver plug-ins, the credential helpers and their keys as JSON, as the
// daemon sends them. It checks that the clean copies have safe text in
// the limits, and that the clean functions do not change their input.
func FuzzOrgSinkText(f *testing.F) {
	f.Add([]byte(`{"state":"active","dir":"/etc/sandpit/org-policy","name":"Acme\u202e","serial":3,"mode":"closed","max_preset":"balanced",`+
		`"approvals":"off","decision_hooks":2,"error":"bad\u001b[31m","key_id":"RWQ","rules":[{"id":"o-1","kind":"network","decision":"deny","hosts":["x.com"],"source":"org","locked":true}],`+
		`"constraints":{"helpers":["vault","\u2028"],"sinks":["siem"],"plugins":"off","kits_allowed":["docker.io/acme/*"]}}`),
		[]byte(`[{"name":"siem","type":"otlp","format":"ocsf","state":"failing","locked":true,"protocol":"grpc","last_error":"x\u0000y","dropped":-1,"types":["a","\u202e"]}]`),
		[]byte(`[{"name":"fc","path":"/opt/fc\u202e","sha256":"ab","state":"failed","kind":"microvm","error":"e\u001b","capabilities":["gpu"]}]`),
		[]byte(`[{"name":"vault","path":"/usr/bin/sandpit-credential-vault","version":"1\u202e"},{"name":"Bad","path":"/x"}]`),
		[]byte(`[{"key":"secret/data/x#k","description":"d\u0007"},{"key":"bad\u202e"},{"key":""}]`))
	f.Add([]byte(`null`), []byte(`null`), []byte(`null`), []byte(`null`), []byte(`null`))
	f.Add([]byte(`{"state":"","rules":[],"constraints":{}}`), []byte(`[]`), []byte(`[]`), []byte(`[]`), []byte(`[]`))
	f.Fuzz(func(t *testing.T, org, sinks, plugins, helpers, keys []byte) {
		var p *api.OrgPolicy
		if json.Unmarshal(org, &p) == nil {
			before, _ := json.Marshal(p)
			out := cleanOrgPolicy(p)
			after, _ := json.Marshal(p)
			if string(before) != string(after) {
				t.Fatal("cleanOrgPolicy changed its input")
			}
			checkOrgPolicy(t, out)
		}
		var sl []api.EventSink
		if json.Unmarshal(sinks, &sl) == nil {
			before, _ := json.Marshal(sl)
			out := cleanSinks(sl)
			after, _ := json.Marshal(sl)
			if string(before) != string(after) {
				t.Fatal("cleanSinks changed its input")
			}
			if out == nil || len(out) > maxSinks || len(out) != min(len(sl), maxSinks) {
				t.Fatalf("%d sinks of %d", len(out), len(sl))
			}
			for _, s := range out {
				orgText(t, "sink name", s.Name, maxSinkWord)
				orgText(t, "sink type", string(s.Type), maxSinkWord)
				orgText(t, "sink state", string(s.State), maxSinkWord)
				orgText(t, "sink format", string(s.Format), maxSinkWord)
				orgPtr(t, "sink protocol", (*string)(s.Protocol), maxOrgWord)
				orgPtr(t, "sink error", s.LastError, maxErrorText)
				orgList(t, "sink types", s.Types, maxSinkTypes, maxSinkWord)
				for _, n := range []*int64{s.Delivered, s.Dropped, s.Failed} {
					if n != nil && *n < 0 {
						t.Fatalf("counter %d", *n)
					}
				}
				if s.Queued != nil && *s.Queued < 0 {
					t.Fatalf("queued %d", *s.Queued)
				}
			}
		}
		var pl []api.DriverPlugin
		if json.Unmarshal(plugins, &pl) == nil {
			before, _ := json.Marshal(pl)
			out := cleanPlugins(pl)
			after, _ := json.Marshal(pl)
			if string(before) != string(after) {
				t.Fatal("cleanPlugins changed its input")
			}
			if out == nil || len(out) != min(len(pl), maxPlugins) {
				t.Fatalf("%d plug-ins of %d", len(out), len(pl))
			}
			for _, p := range out {
				orgText(t, "plug-in name", p.Name, maxSinkWord)
				orgText(t, "plug-in path", p.Path, maxPathText)
				orgText(t, "plug-in sha256", p.Sha256, maxSinkWord)
				orgText(t, "plug-in state", string(p.State), maxSinkWord)
				orgPtr(t, "plug-in kind", p.Kind, maxSinkWord)
				orgPtr(t, "plug-in error", p.Error, maxErrorText)
				orgList(t, "capabilities", p.Capabilities, maxSinkTypes, maxSinkWord)
			}
		}
		var hl []api.SecretHelper
		if json.Unmarshal(helpers, &hl) == nil {
			before, _ := json.Marshal(hl)
			out := cleanHelpers(hl)
			after, _ := json.Marshal(hl)
			if string(before) != string(after) {
				t.Fatal("cleanHelpers changed its input")
			}
			if out == nil || len(out) > maxHelpers {
				t.Fatalf("%d helpers", len(out))
			}
			for _, h := range out {
				if !validHelperName(h.Name) {
					t.Fatalf("helper name %q", h.Name)
				}
				orgText(t, "helper path", h.Path, maxPathText)
				orgPtr(t, "helper version", h.Version, maxHelperVersion)
			}
		}
		var kl []api.SecretHelperKey
		if json.Unmarshal(keys, &kl) == nil {
			before, _ := json.Marshal(kl)
			out := cleanHelperKeys(kl)
			after, _ := json.Marshal(kl)
			if string(before) != string(after) {
				t.Fatal("cleanHelperKeys changed its input")
			}
			if out.Keys == nil || len(out.Keys) > MaxHelperKeys || out.More < 0 || len(out.Keys)+out.More != len(kl) {
				t.Fatalf("%d keys, more %d, of %d", len(out.Keys), out.More, len(kl))
			}
			total := 0
			for _, k := range out.Keys {
				if !validHelperKey(k.Key) {
					t.Fatalf("key %q", k.Key)
				}
				total += len(k.Key)
				if k.Description != nil {
					orgPtr(t, "key description", k.Description, maxHelperDescription)
					total += len(*k.Description)
				}
			}
			if total > maxHelperKeyText {
				t.Fatalf("the keys have %d bytes", total)
			}
		}
	})
}

// checkOrgPolicy checks the text and the limits of a clean organisation
// policy.
func checkOrgPolicy(t *testing.T, p *api.OrgPolicy) {
	t.Helper()
	if p == nil {
		t.Fatal("cleanOrgPolicy returned nil")
	}
	orgText(t, "state", string(p.State), maxOrgWord)
	orgText(t, "dir", p.Dir, maxPathText)
	orgPtr(t, "name", p.Name, maxOrgItem)
	orgPtr(t, "key ID", p.KeyId, maxOrgItem)
	orgPtr(t, "error", p.Error, maxErrorText)
	orgPtr(t, "approvals", (*string)(p.Approvals), maxOrgWord)
	orgPtr(t, "mode", (*string)(p.Mode), maxOrgWord)
	orgPtr(t, "preset", (*string)(p.Preset), maxOrgWord)
	orgPtr(t, "max preset", (*string)(p.MaxPreset), maxOrgWord)
	if p.DecisionHooks != nil && *p.DecisionHooks < 0 {
		t.Fatalf("decision hooks %d", *p.DecisionHooks)
	}
	if p.Rules != nil && len(*p.Rules) > maxOrgRules {
		t.Fatalf("%d rules", len(*p.Rules))
	}
	if c := p.Constraints; c != nil {
		for _, l := range []struct {
			what string
			p    *[]string
		}{
			{"backends", c.Backends}, {"kit capabilities", c.DeniedKitCapabilities}, {"helpers", c.Helpers},
			{"kits", c.KitsAllowed}, {"sinks", c.Sinks}, {"workspace modes", c.WorkspaceModes},
			{"signed images", c.SignedImages},
		} {
			orgList(t, l.what, l.p, maxOrgList, maxOrgItem)
		}
		for _, w := range []*api.OrgSwitch{c.BrowserShim, c.Docker, c.ImportEnv, c.MirrorHostCredentials, c.Plugins, c.SshAgent} {
			orgPtr(t, "switch", (*string)(w), maxOrgWord)
		}
	}
}

func orgText(t *testing.T, what, s string, max int) {
	t.Helper()
	checkText(t, what, s)
	if len(s) > max+3 {
		t.Fatalf("%s has %d bytes, more than %d", what, len(s), max)
	}
}

func orgPtr(t *testing.T, what string, s *string, max int) {
	t.Helper()
	if s != nil {
		orgText(t, what, *s, max)
	}
}

func orgList(t *testing.T, what string, p *[]string, maxItems, max int) {
	t.Helper()
	if p == nil {
		return
	}
	if len(*p) > maxItems {
		t.Fatalf("%s has %d items", what, len(*p))
	}
	for _, v := range *p {
		if v == "" {
			t.Fatalf("%s has an empty item", what)
		}
		orgText(t, what, v, max)
	}
}
