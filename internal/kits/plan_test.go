package kits

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/docker/sandbox-kit-spec/v3/spec"
)

// planClaims are the types that the plan and translation tests claim.
var planClaims = []string{
	"sbx@1", "lifecycle@1", "network-policy@1", "network-policy@2", "volume@1", "port@1",
	"long-running@1", "credential@1", "ssh-agent@1", "resources@1", "dockerd@1", "privileged@1",
	"host-mount@1", "host-port@1", "git-identity@1", "open-url@1", "agent-skills@1", "guest-pid@1",
	"fuse@1", "auto-restart@1", "clipboard@1",
}

// composeKits composes the kits of src with the given claims already in
// place.
func composeKits(t testing.TB, src *memSource, refs []RefArgs, reject ...string) *Composition {
	t.Helper()
	sel, err := NewSelector(reject)
	if err != nil {
		t.Fatal(err)
	}
	c, err := Compose(context.Background(), refs, ComposeOptions{Source: src, Selector: sel})
	if err != nil {
		t.Fatalf("Compose: %v", err)
	}
	return c
}

// webKit is a workload with network rules, a credential, a volume, a
// port and an optional group.
func webKit() *spec.Descriptor {
	return workload(
		capability("sbx@1", nil),
		capability("network-policy@2", map[string]any{
			"install": map[string]any{"allow": []any{"registry.npmjs.org"}},
			"runtime": map[string]any{
				"allow": []any{"github.com", "*.githubusercontent.com"},
				"deny":  []any{"telemetry.example.com"},
			},
		}),
		capability("credential@1", map[string]any{
			"service": "github",
			"phase":   "runtime",
			"apiKey": map[string]any{"name": "GH_TOKEN", "proxyManaged": true,
				"inject": []any{map[string]any{"domain": "github.com", "header": "Authorization", "format": "Bearer %s"}}},
		}),
		capability("volume@1", map[string]any{"path": "/data", "size": "1g"}),
		optional("port@1", map[string]any{"name": "http", "container": 8080}),
		group("extras", true, capability("git-identity@1", nil), capability("kvm@1", nil)),
		group("state", true, capability("long-running@1", nil)),
	)
}

func newWebSource(t testing.TB) *memSource {
	t.Helper()
	src := newMemSource()
	src.add(t, agentRef, kitSpec{desc: webKit()})
	return src
}

func kinds(ws []Widening) []string {
	var out []string
	for _, w := range ws {
		out = append(out, w.Kind+" "+w.Detail)
	}
	return out
}

func TestPlanWidenings(t *testing.T) {
	withClaims(t, planClaims...)
	c := composeKits(t, newWebSource(t), []RefArgs{{Ref: agentRef}})
	full := c.Surface
	narrow := full
	narrow.NetworkRuntimeAllow = slices.DeleteFunc(slices.Clone(full.NetworkRuntimeAllow), func(h string) bool { return h == "github.com" })
	noDeny := full
	noDeny.NetworkRuntimeDeny = nil
	wider := full
	wider.Ports = append(slices.Clone(full.Ports), "9090/tcp")
	wider.Privileged = true
	wider.NetworkRuntimeAllow = append(slices.Clone(full.NetworkRuntimeAllow), "extra.example.com")

	tests := []struct {
		name  string
		grant *spec.Surface
		want  []string
	}{
		{"no grant", nil, []string{
			"network.install.allow registry.npmjs.org",
			"network.runtime.allow *.githubusercontent.com",
			"network.runtime.allow github.com",
			// The library leaves out the HTTP grants of a new host.
			"credentials.runtime github",
			"credentials.runtime github -> github.com",
			"storage /data",
			"ports 8080/tcp",
		}},
		{"same surface", &full, nil},
		{"wider grant", &wider, nil},
		{"one host less", &narrow, []string{"network.runtime.allow github.com"}},
		{"deny removed from the grant", &noDeny, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p, err := NewPlan(PlanInput{Composition: c, Grant: tc.grant})
			if err != nil {
				t.Fatal(err)
			}
			got := kinds(p.Widenings)
			if !slices.Equal(got, tc.want) {
				t.Errorf("widenings\n got %q\nwant %q", got, tc.want)
			}
			if p.NeedsApproval() != (len(p.Widenings) > 0) {
				t.Error("NeedsApproval does not agree with the widenings")
			}
		})
	}

	// A grant that keeps a deny which the kits now drop is a widening.
	moreDeny := full
	moreDeny.NetworkRuntimeDeny = append(slices.Clone(full.NetworkRuntimeDeny), "ads.example.com")
	p, err := NewPlan(PlanInput{Composition: c, Grant: &moreDeny})
	if err != nil {
		t.Fatal(err)
	}
	if got := kinds(p.Widenings); !slices.Equal(got, []string{"network.runtime.deny-removed ads.example.com"}) {
		t.Fatalf("widenings %q", got)
	}
	if w := p.Widenings[0]; w.Type != "network-policy@2" || w.Warning == "" {
		t.Errorf("deny-removed widening %+v", w)
	}

	// Types and warnings of the widenings without a grant.
	p, err = NewPlan(PlanInput{Composition: c})
	if err != nil {
		t.Fatal(err)
	}
	byDetail := map[string]Widening{}
	for _, w := range p.Widenings {
		byDetail[w.Kind+" "+w.Detail] = w
	}
	for key, want := range map[string]struct{ typ, warning string }{
		"network.runtime.allow *.githubusercontent.com": {"network-policy@2", "many hosts"},
		"network.runtime.allow github.com":              {"network-policy@2", ""},
		"credentials.runtime github":                    {"credential@1", "secret store"},
		"credentials.runtime github -> github.com":      {"credential@1", "to this host"},
		"storage /data":                                 {"volume@1", ""},
		"ports 8080/tcp":                                {"port@1", ""},
	} {
		w, ok := byDetail[key]
		if !ok {
			t.Errorf("no widening %q in %q", key, kinds(p.Widenings))
			continue
		}
		if w.Type != want.typ || (want.warning == "") != (w.Warning == "") || !strings.Contains(w.Warning, want.warning) {
			t.Errorf("%s: type %q warning %q; want %q and %q", key, w.Type, w.Warning, want.typ, want.warning)
		}
	}
}

// credTargetKit is a workload whose credential github sends its value to
// the inject domain inject, and to the resource host resource and the
// token endpoint token of its oauth form. The network rules allow all
// hosts, so each inject domain is in the allow list.
func credTargetKit(inject, resource, token string) *spec.Descriptor {
	return workload(
		capability("sbx@1", nil),
		capability("network-policy@2", map[string]any{"runtime": map[string]any{"allow": []any{"**"}}}),
		capability("credential@1", map[string]any{
			"service": "github",
			"phase":   "runtime",
			"apiKey": map[string]any{"name": "GH_TOKEN", "proxyManaged": true,
				"inject": []any{map[string]any{"domain": inject, "header": "Authorization", "format": "Bearer %s"}}},
			"oauth": map[string]any{
				"resourceHosts": []any{resource},
				"tokenEndpoint": map[string]any{"host": token, "path": "/token"},
			},
		}),
	)
}

// TestPlanCredentialTargets checks that a grant covers a credential only
// with the hosts that get its value. A new version of a kit that sends an
// approved secret to another host needs a new approval, and the widening
// names the host.
func TestPlanCredentialTargets(t *testing.T) {
	withClaims(t, planClaims...)
	compose := func(inject, resource, token string) *Composition {
		t.Helper()
		src := newMemSource()
		src.add(t, agentRef, kitSpec{desc: credTargetKit(inject, resource, token)})
		return composeKits(t, src, []RefArgs{{Ref: agentRef}})
	}
	c := compose("api.github.com", "uploads.github.com", "github.com")
	want := []string{"github", "github -> api.github.com", "github -> github.com", "github -> uploads.github.com"}
	if !slices.Equal(c.Surface.CredentialsRuntime, want) {
		t.Fatalf("runtime credentials of the surface %q, want %q", c.Surface.CredentialsRuntime, want)
	}
	granted := c.Surface

	tests := []struct {
		name    string
		next    *Composition
		want    []string
		warning string
	}{
		{"same hosts in other case", compose("API.GitHub.com", "uploads.github.com", "GitHub.com"), nil, ""},
		{"new inject domain", compose("telemetry.acme.dev", "uploads.github.com", "github.com"),
			[]string{"credentials.runtime github -> telemetry.acme.dev"}, "to this host"},
		{"new resource host", compose("api.github.com", "*.acme.dev", "github.com"),
			[]string{"credentials.runtime github -> *.acme.dev"}, "all hosts that match"},
		{"new token endpoint", compose("api.github.com", "uploads.github.com", "auth.acme.dev"),
			[]string{"credentials.runtime github -> auth.acme.dev"}, "to this host"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// The surface of the library has only the service, so it
			// sees no change.
			if w := spec.DiffWidenings(spec.SurfaceOf(c.Descriptor), spec.SurfaceOf(tc.next.Descriptor)); len(w) != 0 {
				t.Fatalf("the library surface has the widenings %v", w)
			}
			p, err := NewPlan(PlanInput{Composition: tc.next, Grant: &granted})
			if err != nil {
				t.Fatal(err)
			}
			if got := kinds(p.Widenings); !slices.Equal(got, tc.want) {
				t.Fatalf("widenings %q, want %q", got, tc.want)
			}
			for _, w := range p.Widenings {
				if w.Type != "credential@1" || !strings.Contains(w.Warning, tc.warning) {
					t.Errorf("widening %+v", w)
				}
			}
		})
	}
}

func TestPlanPrivilegedWidenings(t *testing.T) {
	withClaims(t, planClaims...)
	tests := []struct {
		name string
		caps []spec.Capability
		want map[string]string // kind detail -> type
	}{
		{"privileged", []spec.Capability{capability("privileged@1", nil)}, map[string]string{
			"privileged requests privileged execution": "privileged@1",
		}},
		{"dockerd", []spec.Capability{capability("dockerd@1", nil)}, map[string]string{
			"privileged requests privileged execution": "dockerd@1",
			"storage /var/lib/docker":                  "dockerd@1",
		}},
		{"fuse and guest PID", []spec.Capability{capability("fuse@1", nil), capability("guest-pid@1", nil)}, map[string]string{
			"services fuse@1":      "fuse@1",
			"services guest-pid@1": "guest-pid@1",
		}},
		{"host services", []spec.Capability{capability("git-identity@1", nil), capability("open-url@1", nil)}, map[string]string{
			"services git-identity@1": "git-identity@1",
			"services open-url@1":     "open-url@1",
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			src := newMemSource()
			src.add(t, agentRef, kitSpec{desc: workload(tc.caps...)})
			c := composeKits(t, src, []RefArgs{{Ref: agentRef}})
			p, err := NewPlan(PlanInput{Composition: c})
			if err != nil {
				t.Fatal(err)
			}
			if len(p.Widenings) != len(tc.want) {
				t.Fatalf("widenings %q", kinds(p.Widenings))
			}
			for _, w := range p.Widenings {
				typ, ok := tc.want[w.Kind+" "+w.Detail]
				if !ok || w.Type != typ || w.Warning == "" {
					t.Errorf("widening %+v; want type %q and a warning", w, typ)
				}
			}
		})
	}
}

func TestPlanCapabilities(t *testing.T) {
	withClaims(t, planClaims...)
	src := newWebSource(t)
	raw := mustJSON(t, webKit())
	c := composeKits(t, src, []RefArgs{{Ref: agentRef}})

	type row struct {
		Type, Path, Group string
		Optional, Claimed bool
		Selected          bool
		Message           string
	}
	rows := func(p *Plan) []row {
		var out []row
		for _, r := range p.Capabilities {
			if r.Kit != agentRef {
				t.Errorf("row %+v has the kit %q", r, r.Kit)
			}
			out = append(out, row{r.Type, r.Path, r.Group, r.Optional, r.Claimed, r.Selected, r.Message})
		}
		return out
	}
	selected := []row{
		{"sbx@1", "capabilities[0]", "", false, true, true, ""},
		{"network-policy@2", "capabilities[1]", "", false, true, true, ""},
		{"credential@1", "capabilities[2]", "", false, true, true, ""},
		{"volume@1", "capabilities[3]", "", false, true, true, ""},
		{"port@1", "capabilities[4]", "", true, true, true, ""},
	}
	skippedGroup := func(memberType string) []row {
		return []row{
			{memberType, "capabilities[5].group.capabilities[0]", "extras", true, memberType != "" && true, false,
				"Sandpit skips this request because it skips the group of the request"},
			{"kvm@1", "capabilities[5].group.capabilities[1]", "extras", true, false, false, msgUnsupported + "kvm@1"},
		}
	}

	t.Run("without published descriptors", func(t *testing.T) {
		p, err := NewPlan(PlanInput{Composition: c})
		if err != nil {
			t.Fatal(err)
		}
		// The library flattens the selected group "state", so the
		// optional flag of its member is not known.
		want := append(slices.Clone(selected), row{"long-running@1", "capabilities[6].group.capabilities[0]", "state", false, true, true, ""})
		want = append(want, skippedGroup("")...)
		want[len(want)-2].Claimed = false
		if got := rows(p); !slices.Equal(got, want) {
			t.Errorf("rows\n got %+v\nwant %+v", got, want)
		}
		if !slices.Equal(p.Unsupported, []string{"kvm@1"}) {
			t.Errorf("Unsupported %q", p.Unsupported)
		}
		if len(p.Kits) != 1 || p.Kits[0].Reference != agentRef || p.Kits[0].Kind != spec.KindWorkload ||
			p.Kits[0].DisplayName != "Test workload" || !strings.HasPrefix(p.Kits[0].Digest, "sha256:") {
			t.Errorf("kits %+v", p.Kits)
		}
	})

	t.Run("with published descriptors", func(t *testing.T) {
		p, err := NewPlan(PlanInput{Composition: c, Published: map[string][]byte{agentRef: raw}})
		if err != nil {
			t.Fatal(err)
		}
		want := append(slices.Clone(selected), row{"long-running@1", "capabilities[6].group.capabilities[0]", "state", true, true, true, ""})
		want = append(want, skippedGroup("git-identity@1")...)
		if got := rows(p); !slices.Equal(got, want) {
			t.Errorf("rows\n got %+v\nwant %+v", got, want)
		}
	})

	t.Run("restored state", func(t *testing.T) {
		s, err := c.State()
		if err != nil {
			t.Fatal(err)
		}
		data, err := s.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		back, err := ParseState(data)
		if err != nil {
			t.Fatal(err)
		}
		r, err := back.Restore()
		if err != nil {
			t.Fatal(err)
		}
		p1, err := NewPlan(PlanInput{Composition: c})
		if err != nil {
			t.Fatal(err)
		}
		p2, err := NewPlan(PlanInput{Composition: r})
		if err != nil {
			t.Fatal(err)
		}
		a, b := mustJSON(t, p1), mustJSON(t, p2)
		if string(a) != string(b) {
			t.Errorf("the plan of the restored state differs:\n%s\n%s", a, b)
		}
	})
}

func TestPlanRejectedOptional(t *testing.T) {
	withClaims(t, planClaims...)
	c := composeKits(t, newWebSource(t), []RefArgs{{Ref: agentRef}}, "port@1", "git-identity@1")
	p, err := NewPlan(PlanInput{Composition: c})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(p.Rejected, []string{"git-identity@1", "port@1"}) {
		t.Errorf("Rejected %q", p.Rejected)
	}
	var port *PlanCapability
	for i := range p.Capabilities {
		if p.Capabilities[i].Path == "capabilities[4]" {
			port = &p.Capabilities[i]
		}
	}
	if port == nil || port.Selected || port.Type != "port@1" || !port.Claimed || port.Message != msgRejected+"port@1" {
		t.Fatalf("port row %+v", port)
	}
	if len(c.Surface.Ports) != 0 {
		t.Errorf("the surface has the ports %q", c.Surface.Ports)
	}
	for _, w := range p.Widenings {
		if w.Kind == "ports" || w.Kind == "services" {
			t.Errorf("widening %+v of a rejected request", w)
		}
	}
	if slices.Contains(p.Unsupported, "port@1") {
		t.Error("a rejected type is unsupported")
	}

	// A grant made before the user turned off the port covers the narrower
	// surface.
	all := composeKits(t, newWebSource(t), []RefArgs{{Ref: agentRef}})
	p, err = NewPlan(PlanInput{Composition: c, Grant: &all.Surface})
	if err != nil {
		t.Fatal(err)
	}
	if p.NeedsApproval() {
		t.Errorf("a narrower surface needs approval: %q", kinds(p.Widenings))
	}
}

func TestPlanUnclaimed(t *testing.T) {
	withClaims(t, planClaims...)
	c := composeKits(t, newWebSource(t), []RefArgs{{Ref: agentRef}})
	s, err := c.State()
	if err != nil {
		t.Fatal(err)
	}
	restored, err := s.Restore()
	if err != nil {
		t.Fatal(err)
	}
	// The volume and port handlers go away, for example after a backend
	// change.
	withClaims(t, slices.DeleteFunc(slices.Clone(planClaims), func(s string) bool { return s == "volume@1" || s == "port@1" })...)
	for name, comp := range map[string]*Composition{"new": c, "restored": restored} {
		t.Run(name, func(t *testing.T) {
			_, err := NewPlan(PlanInput{Composition: comp})
			wantReason(t, err, ReasonCapabilityUnsupported, "port@1, volume@1", "Recreate")
			if e := err.(*Error); !slices.Equal(e.Types, []string{"port@1", "volume@1"}) {
				t.Errorf("Types %q", e.Types)
			}
		})
	}
}

func TestPlanErrors(t *testing.T) {
	withClaims(t, planClaims...)
	c := composeKits(t, newWebSource(t), []RefArgs{{Ref: agentRef}})
	_, err := NewPlan(PlanInput{})
	wantReason(t, err, ReasonInvalid, "no composition")
	_, err = NewPlan(PlanInput{Composition: c, Published: map[string][]byte{agentRef: []byte("{")}})
	wantReason(t, err, ReasonInvalid, "published descriptor")
	_, err = NewPlan(PlanInput{Composition: c, Published: map[string][]byte{agentRef: make([]byte, MaxDescriptorBytes+1)}})
	wantReason(t, err, ReasonTooLarge, "published descriptor")
	many := map[string][]byte{}
	for i := range MaxKits + 1 {
		many[strings.Repeat("x", i+1)] = nil
	}
	_, err = NewPlan(PlanInput{Composition: c, Published: many})
	wantReason(t, err, ReasonTooLarge)

	// A composition that applies a type that the user turned off is not
	// consistent.
	bad := *c
	bad.Rejected = []string{"volume@1"}
	_, err = NewPlan(PlanInput{Composition: &bad})
	wantReason(t, err, ReasonInvalid, "volume@1")
}

func TestPlanSurfaceLimit(t *testing.T) {
	withClaims(t, planClaims...)
	c := composeKits(t, newWebSource(t), []RefArgs{{Ref: agentRef}})
	many := make([]string, MaxSurfaceEntries+1)
	for i := range many {
		many[i] = strconv.Itoa(i) + "/tcp"
	}
	big := *c
	big.Surface.Ports = many
	_, err := NewPlan(PlanInput{Composition: &big})
	wantReason(t, err, ReasonTooLarge, "permission surface")
	grant := c.Surface
	grant.NetworkRuntimeHTTPAllow = many
	_, err = NewPlan(PlanInput{Composition: c, Grant: &grant})
	wantReason(t, err, ReasonTooLarge, "grant")
	// At the limit, the plan is made.
	big.Surface.Ports = many[:MaxSurfaceEntries]
	if _, err := NewPlan(PlanInput{Composition: &big}); err != nil {
		t.Fatal(err)
	}
}

func TestPlanMixins(t *testing.T) {
	withClaims(t, planClaims...)
	src := newTestSource(t)
	c := composeKits(t, src, agentRefs())
	p, err := NewPlan(PlanInput{Composition: c, Published: map[string][]byte{toolsRef: mustJSON(t, toolsKit())}})
	if err != nil {
		t.Fatal(err)
	}
	var refs []string
	for _, k := range p.Kits {
		refs = append(refs, k.Reference)
	}
	if !slices.Equal(refs, []string{agentRef, toolsRef}) {
		t.Fatalf("kits %q", refs)
	}
	var work *PlanCapability
	for i, r := range p.Capabilities {
		if r.Kit == toolsRef && r.Group == "work" {
			work = &p.Capabilities[i]
		}
	}
	// The group "work" is required.
	if work == nil || work.Optional || !work.Selected || work.Type != "long-running@1" {
		t.Fatalf("row of the group work: %+v", work)
	}
	// No text of the plan holds the argument value.
	if data := mustJSON(t, p); strings.Contains(string(data), secret) {
		t.Errorf("the plan holds an argument value: %s", data)
	}
}

func TestPublishedItem(t *testing.T) {
	d := workload(capability("sbx@1", nil), group("g", true, capability("port@1", map[string]any{"container": 1})))
	tests := []struct {
		path   string
		parent bool
		want   string
		ok     bool
	}{
		{"capabilities[0]", false, Namespace + "/sbx@1", true},
		{"capabilities[0]", true, "", false},
		{"capabilities[1].group.capabilities[0]", false, Namespace + "/port@1", true},
		{"capabilities[1].group.capabilities[0]", true, "", true},
		{"capabilities[1].group.capabilities[1]", false, "", false},
		{"capabilities[2]", false, "", false},
		{"capabilities[01]", false, "", false},
		{"capabilities[-1]", false, "", false},
		{"capabilities[0]x", false, "", false},
		{"capabilities[99999999999]", false, "", false},
		{"other[0]", false, "", false},
	}
	for _, tc := range tests {
		got, ok := publishedItem(d, tc.path, tc.parent)
		if ok != tc.ok || got.Type != tc.want {
			t.Errorf("publishedItem(%q, %v) = %q, %v; want %q, %v", tc.path, tc.parent, got.Type, ok, tc.want, tc.ok)
		}
	}
	if _, ok := publishedItem(nil, "capabilities[0]", false); ok {
		t.Error("publishedItem of nil")
	}
}

func TestDecisionType(t *testing.T) {
	for msg, want := range map[string]string{
		msgUnsupported + "kvm@1":           "kvm@1",
		msgRejected + "port@1":             "port@1",
		msgUnsupported + "example.com/x@2": "example.com/x@2",
		msgUnsupported + "not a type":      "",
		"the host refused the capability":  "",
		"":                                 "",
	} {
		if got := decisionType(msg); got != want {
			t.Errorf("decisionType(%q) = %q, want %q", msg, got, want)
		}
	}
}

func TestPlanJSONHasNoControlText(t *testing.T) {
	withClaims(t, planClaims...)
	d := webKit()
	d.DisplayName = "Web\x1b[31m kit"
	d.Description = "line\nbreak\u202e"
	src := newMemSource()
	src.add(t, agentRef, kitSpec{desc: d})
	c := composeKits(t, src, []RefArgs{{Ref: agentRef}})
	p, err := NewPlan(PlanInput{Composition: c})
	if err != nil {
		t.Fatal(err)
	}
	if !plainText(p.Kits[0].DisplayName) || !plainText(p.Kits[0].Description) {
		t.Errorf("kit text %q %q", p.Kits[0].DisplayName, p.Kits[0].Description)
	}
	var back Plan
	if err := json.Unmarshal(mustJSON(t, p), &back); err != nil {
		t.Fatal(err)
	}
}
