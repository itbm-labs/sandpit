package orgpolicy

import (
	"slices"
	"strings"
	"testing"
)

// allChecks calls each check of c with a value that the document of
// testDoc refuses or allows, and returns the results by name.
func allChecks(c *Constraints) map[string]bool {
	return map[string]bool{
		"backend libkrun":        c.BackendAllowed("libkrun"),
		"backend docker":         c.BackendAllowed("docker"),
		"mode direct":            c.WorkspaceModeAllowed("direct"),
		"mode clone":             c.WorkspaceModeAllowed("clone"),
		"helper vault":           c.HelperAllowed("vault"),
		"helper pass":            c.HelperAllowed("pass"),
		"ssh agent":              c.SSHAgentAllowed(),
		"browser shim":           c.BrowserShimAllowed(),
		"docker":                 c.DockerAllowed(),
		"plugins":                c.PluginsAllowed(),
		"display":                c.DisplayAllowed(),
		"import env":             c.ImportEnvAllowed(),
		"mirror host creds":      c.MirrorHostCredentialsAllowed(),
		"kit of acme":            c.KitAllowed("ghcr.io/acme/kits/node:1.2"),
		"kit of others":          c.KitAllowed("docker.io/evil/kit:1"),
		"capability docker-auth": c.KitCapabilityAllowed("com.docker.sandbox/docker-auth@1"),
		"capability git":         c.KitCapabilityAllowed("com.docker.sandbox/git-credentials@1"),
	}
}

func TestConstraintsNil(t *testing.T) {
	var c *Constraints
	for name, ok := range allChecks(c) {
		if !ok {
			t.Errorf("nil constraints refuse %s", name)
		}
	}
	if c.FailClosed() || c.SinkNames() != nil {
		t.Errorf("nil constraints: FailClosed %v, sinks %v", c.FailClosed(), c.SinkNames())
	}
	if (*Bundle)(nil).Constraints() != nil {
		t.Error("constraints of a nil bundle are not nil")
	}
}

func TestConstraintsClosed(t *testing.T) {
	c := &Constraints{Closed: "the bundle expired"}
	for name, ok := range allChecks(c) {
		if ok {
			t.Errorf("closed constraints allow %s", name)
		}
	}
	if !c.FailClosed() {
		t.Error("FailClosed is false")
	}
	if c.KitAllowed("") || (&Constraints{}).KitAllowed("") || (&Constraints{}).KitCapabilityAllowed("") {
		t.Error("an empty reference is allowed")
	}
}

func TestConstraintsNoKits(t *testing.T) {
	c := &Constraints{NoKits: true, KitsAllowed: []string{"**"}}
	if c.KitAllowed("ghcr.io/acme/node:1") {
		t.Error("NoKits allows a kit")
	}
	if !c.BackendAllowed("vz") || !c.KitCapabilityAllowed("com.docker.sandbox/git@1") || c.FailClosed() {
		t.Error("NoKits changes another check")
	}
}

func TestConstraintsOfBundle(t *testing.T) {
	d, err := ParseDocument([]byte(testDoc))
	if err != nil {
		t.Fatal(err)
	}
	b := &Bundle{Doc: *d}
	c := b.Constraints()
	want := map[string]bool{
		"backend libkrun":        true,
		"backend docker":         false,
		"mode direct":            true,
		"mode clone":             false,
		"helper vault":           true,
		"helper pass":            false,
		"ssh agent":              false,
		"browser shim":           true,
		"docker":                 true,
		"plugins":                false,
		"display":                false,
		"import env":             false,
		"mirror host creds":      false,
		"kit of acme":            true,
		"kit of others":          false,
		"capability docker-auth": false,
		"capability git":         true,
	}
	for name, ok := range allChecks(c) {
		if ok != want[name] {
			t.Errorf("%s = %v; want %v", name, ok, want[name])
		}
	}
	if c.FailClosed() {
		t.Error("FailClosed is true")
	}
	if got := c.SinkNames(); !slices.Equal(got, []string{"acme-siem"}) {
		t.Errorf("SinkNames = %v", got)
	}
	// The lists are copies.
	c.Backends[0] = "changed"
	c.KitsAllowed[0] = "changed"
	if b.Doc.Sandboxes.Backends[0] != "libkrun" || b.Doc.Kits.Allowed[0] != "ghcr.io/acme/kits/**" {
		t.Error("Constraints shares a list with the bundle")
	}

	// A minimal document allows all.
	m, err := ParseDocument([]byte(minimalDoc))
	if err != nil {
		t.Fatal(err)
	}
	for name, ok := range allChecks((&Bundle{Doc: *m}).Constraints()) {
		if !ok {
			t.Errorf("the minimal document refuses %s", name)
		}
	}
}

func TestConstraintsFor(t *testing.T) {
	d, err := ParseDocument([]byte(testDoc))
	if err != nil {
		t.Fatal(err)
	}
	b := &Bundle{Doc: *d}
	if c := ConstraintsFor(nil, Status{State: StateNone}); c != nil {
		t.Errorf("none: %+v", c)
	}
	if c := ConstraintsFor(b, Status{State: StateActive}); c == nil || c.FailClosed() || c.BackendAllowed("docker") {
		t.Errorf("active: %+v", c)
	}
	cases := []struct {
		b    *Bundle
		st   Status
		want string
	}{
		{nil, Status{State: StateInvalid, Error: "the signature does not match"}, "the signature does not match"},
		{b, Status{State: StateExpired, Error: "the bundle expired"}, "the bundle expired"},
		{nil, Status{State: StateActive}, "not valid"},
		{nil, Status{State: "unknown"}, "not valid"},
	}
	for _, c := range cases {
		got := ConstraintsFor(c.b, c.st)
		if !got.FailClosed() || !strings.Contains(got.Closed, c.want) || got.BackendAllowed("libkrun") {
			t.Errorf("ConstraintsFor(%s) = %+v; want closed with %q", c.st.State, got, c.want)
		}
	}
}

func TestMatchKitRef(t *testing.T) {
	cases := []struct {
		pattern, ref string
		want         bool
	}{
		{"ghcr.io/acme/node", "ghcr.io/acme/node", true},
		{"ghcr.io/acme/node", "ghcr.io/acme/node:1.2", true},
		{"ghcr.io/acme/node", "ghcr.io/acme/node@sha256:abc", true},
		{"ghcr.io/acme/node", "ghcr.io/acme/node:1.2@sha256:abc", true},
		{"ghcr.io/acme/node", "ghcr.io/acme/nodejs:1", false},
		{"ghcr.io/acme/node", "ghcr.io/acme/node/sub", false},
		{"ghcr.io/acme/node:1.2", "ghcr.io/acme/node:1.2", true},
		{"ghcr.io/acme/node:1.2", "ghcr.io/acme/node:1.3", false},
		{"ghcr.io/acme/node:1.2", "ghcr.io/acme/node", false},
		{"ghcr.io/acme/node:*", "ghcr.io/acme/node:1.3", true},
		{"ghcr.io/acme/node@sha256:abc", "ghcr.io/acme/node@sha256:abc", true},
		{"ghcr.io/acme/node@sha256:abc", "ghcr.io/acme/node@sha256:abd", false},
		{"ghcr.io/acme/*", "ghcr.io/acme/node:1", true},
		{"ghcr.io/acme/*", "ghcr.io/acme/kits/node:1", false},
		{"ghcr.io/acme/**", "ghcr.io/acme/kits/node:1", true},
		{"ghcr.io/acme/**", "ghcr.io/acme/node", true},
		{"ghcr.io/acme/**", "ghcr.io/acme", true},
		{"ghcr.io/acme/**", "ghcr.io/acmecorp/node", false},
		{"ghcr.io/**/node", "ghcr.io/acme/kits/node:2", true},
		{"ghcr.io/**/node", "ghcr.io/node", true},
		{"ghcr.io/**/node", "ghcr.io/acme/nodes", false},
		{"**", "docker.io/library/kit:1", true},
		{"*", "kit", true},
		{"*", "docker.io/kit", false},
		{"ghcr.io/acme/n*e", "ghcr.io/acme/node", true},
		{"ghcr.io/acme/n*e", "ghcr.io/acme/nod", false},
		{"ghcr.io/**/**/x", "ghcr.io/x", true},
		{"localhost:5000/kit", "localhost:5000/kit:1", true},
		{"localhost:5000/kit", "localhost:5001/kit:1", false},
		{"localhost:5000/*", "localhost:5000/kit", true},
		{"", "kit", false},
		{"kit", "", false},
	}
	for _, c := range cases {
		if got := MatchKitRef(c.pattern, c.ref); got != c.want {
			t.Errorf("MatchKitRef(%q, %q) = %v; want %v", c.pattern, c.ref, got, c.want)
		}
	}
}

// TestMatchKitRefManyStars checks that a pattern with many stars does not
// take exponential time.
func TestMatchKitRefManyStars(t *testing.T) {
	pattern := strings.Repeat("**/", 100) + "x"
	ref := strings.Repeat("a/", 200) + "y"
	if MatchKitRef(pattern, ref) {
		t.Error("match")
	}
	part := strings.Repeat("*a", 200) + "b"
	if MatchKitRef(part, strings.Repeat("a", 1000)) {
		t.Error("match")
	}
}

func TestKitCapabilityAllowed(t *testing.T) {
	c := &Constraints{DeniedKitCapabilities: []string{
		"docker-auth@1",
		"com.docker.sandbox/privileged",
		"com.acme/token@2",
	}}
	cases := map[string]bool{
		"com.docker.sandbox/docker-auth@1": false,
		"com.docker.sandbox/docker-auth@2": true,
		"docker-auth@1":                    false,
		"com.docker.sandbox/privileged@1":  false,
		"com.docker.sandbox/privileged@7":  false,
		"privileged":                       false,
		"com.acme/token@2":                 false,
		"com.acme/token@1":                 true,
		"com.other/privileged@1":           true,
		"com.docker.sandbox/git@1":         true,
	}
	for kind, want := range cases {
		if got := c.KitCapabilityAllowed(kind); got != want {
			t.Errorf("KitCapabilityAllowed(%q) = %v; want %v", kind, got, want)
		}
	}
}

func TestSplitCapability(t *testing.T) {
	cases := map[string][3]string{
		"docker-auth@1":                    {DefaultCapabilityNamespace, "docker-auth", "1"},
		"com.docker.sandbox/docker-auth@1": {DefaultCapabilityNamespace, "docker-auth", "1"},
		"com.acme/x":                       {"com.acme", "x", ""},
		"a/b/c@2":                          {"a/b", "c", "2"},
	}
	for in, want := range cases {
		ns, name, ver := splitCapability(in)
		if [3]string{ns, name, ver} != want {
			t.Errorf("splitCapability(%q) = %q %q %q; want %q", in, ns, name, ver, want)
		}
	}
}
