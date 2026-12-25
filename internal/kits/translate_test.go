package kits

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/policy"
)

var updateGolden = flag.Bool("update-golden", false, "write the translation goldens in testdata/translate")

const toolsMixinRef = "example.com/kits/toolbox:1"

// goldenAgent is a workload with sbx@1 and most capability types, and a
// mixin with more.
func goldenAgent(t testing.TB) (*memSource, []RefArgs) {
	w := workload(
		capability("sbx@1", nil),
		capability("network-policy@2", map[string]any{
			"install": map[string]any{"allow": []any{"registry.npmjs.org", "github.com"}},
			"runtime": map[string]any{
				"allow": []any{
					"github.com",
					map[string]any{"hosts": []any{"api.github.com"}, "methods": []any{"GET", "HEAD"}, "paths": []any{"/repos/**", "/user/"}},
					"*.githubusercontent.com",
					"registry.npmjs.org",
				},
				"deny": []any{
					"telemetry.example.com",
					map[string]any{"hosts": []any{"github.com"}, "methods": []any{"DELETE"}},
				},
			},
		}),
		capability("credential@1", map[string]any{
			"service": "github",
			"phase":   []any{"install", "runtime"},
			"apiKey": map[string]any{"name": "GH_TOKEN", "proxyManaged": true,
				"inject": []any{map[string]any{"domain": "github.com", "header": "Authorization", "format": "Bearer %s"}}},
		}),
		capability("lifecycle@1", map[string]any{
			"install": []any{
				map[string]any{"command": "npm install -g tool", "env": []any{"HOME", "WORKSPACE_DIR", "MODE", "GH_TOKEN"}, "description": "install the tool"},
				map[string]any{"command": []any{"apt-get", "update"}, "user": "0"},
			},
			"startup": []any{
				map[string]any{"command": "tool serve", "background": true, "env": []any{"SANDBOX_NAME", "IS_SANDBOX", "SANDBOX_ID"}},
			},
			"files": []any{
				map[string]any{"path": "/home/agent/.toolrc", "content": "mode=fast\n", "mode": "0600"},
				map[string]any{"path": "/etc/tool.conf", "content": "x", "overwrite": false},
			},
			"interactive": []any{"--tui"},
		}),
		optional("port@1", map[string]any{"name": "http", "container": 8080}),
		capability("ssh-agent@1", map[string]any{"phase": "runtime", "unrestricted": false, "sign": []any{"git"}, "authenticate": []any{"git@github.com"}}),
		capability("resources@1", map[string]any{"cpu": 2, "memory": "4g"}),
		capability("long-running@1", nil),
		capability("volume@1", map[string]any{"path": "/data/", "size": "1.5g", "mode": "0750"}),
	)
	m := mixin("toolbox",
		capability("lifecycle@1", map[string]any{
			"install": []any{map[string]any{"command": "make", "description": "build the tools"}},
		}),
		capability("host-mount@1", map[string]any{"path": "/cache", "mode": "0700"}),
		capability("host-port@1", map[string]any{"host": 5432}),
		optional("credential@1", map[string]any{"service": "npm", "phase": "runtime", "apiKey": map[string]any{"name": "NPM_TOKEN"}}),
	)
	src := newMemSource()
	src.add(t, agentRef, kitSpec{desc: w, env: []string{"PATH=/usr/bin", "MODE=base"}})
	src.add(t, toolsMixinRef, kitSpec{desc: m})
	return src, []RefArgs{{Ref: agentRef}, {Ref: toolsMixinRef}}
}

// goldenDocker is a workload without sbx@1, with the Docker engine, FUSE
// and the guest PID namespace.
func goldenDocker(t testing.TB) (*memSource, []RefArgs) {
	w := workload(
		capability("dockerd@1", map[string]any{"autoStart": false}),
		capability("fuse@1", nil),
		capability("guest-pid@1", nil),
		capability("network-policy@1", map[string]any{
			"install": map[string]any{"allow": []any{"*"}},
			"runtime": map[string]any{"allow": []any{"pypi.org", "files.pythonhosted.org:443"}, "deny": []any{"10.0.0.0/8"}},
		}),
		capability("lifecycle@1", map[string]any{
			"install": []any{map[string]any{"command": "pip install tool"}},
			"startup": []any{
				map[string]any{"command": "dockerd &", "user": "root", "description": "start the engine"},
				map[string]any{"command": "tool check", "user": "1000"},
				map[string]any{"command": "tool warm"},
			},
		}),
		capability("auto-restart@1", nil),
		capability("clipboard@1", map[string]any{"read": []any{"text/plain"}}),
	)
	src := newMemSource()
	src.add(t, agentRef, kitSpec{desc: w})
	return src, []RefArgs{{Ref: agentRef}}
}

func goldenOptions() TranslateOptions {
	return TranslateOptions{Sandbox: "web", SandboxID: "0123456789ab", WorkspaceDir: "/workspace"}
}

func TestTranslateGolden(t *testing.T) {
	withClaims(t, planClaims...)
	for name, kits := range map[string]func(testing.TB) (*memSource, []RefArgs){
		"agent":  goldenAgent,
		"docker": goldenDocker,
	} {
		t.Run(name, func(t *testing.T) {
			src, refs := kits(t)
			c := composeKits(t, src, refs)
			tr, err := Translate(c, goldenOptions())
			if err != nil {
				t.Fatalf("Translate: %v", err)
			}
			got, err := json.MarshalIndent(tr, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, '\n')
			file := filepath.Join("testdata", "translate", name+".json")
			if *updateGolden {
				if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(file, got, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(file)
			if err != nil {
				t.Fatalf("%v (run the test with -update-golden to write it)", err)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("translation of %s differs from %s (run with -update-golden after a deliberate change):\n%s", name, file, got)
			}
			// A restored composition gives the same values, except
			// the launch command, which comes from the image.
			s, err := c.State()
			if err != nil {
				t.Fatal(err)
			}
			r, err := s.Restore()
			if err != nil {
				t.Fatal(err)
			}
			o := goldenOptions()
			o.Env = c.Environment
			tr2, err := Translate(r, o)
			if err != nil {
				t.Fatalf("Translate of the restored state: %v", err)
			}
			tr2.Config.Launch = tr.Config.Launch
			if a, b := mustJSON(t, tr), mustJSON(t, tr2); !bytes.Equal(a, b) {
				t.Errorf("the restored translation differs:\n%s\n%s", a, b)
			}
		})
	}
}

func TestTranslateAgentValues(t *testing.T) {
	withClaims(t, planClaims...)
	src, refs := goldenAgent(t)
	c := composeKits(t, src, refs)
	tr, err := Translate(c, goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	// Hooks: dependency order, users, environment.
	var kitsOf []string
	for _, h := range tr.Config.Install {
		kitsOf = append(kitsOf, h.Kit+" "+h.User)
	}
	if want := []string{agentRef + " ", agentRef + " root", toolsMixinRef + " "}; !slices.Equal(kitsOf, want) {
		t.Errorf("install hooks %q, want %q", kitsOf, want)
	}
	if got := tr.Config.Install[0].Env; !slices.Equal(got, []string{"WORKSPACE_DIR=/workspace", "MODE=base"}) {
		t.Errorf("install hook env %q", got)
	}
	if got := tr.InstallEnv[0]; !slices.Equal(got, []string{"HOME", "WORKSPACE_DIR", "MODE", "GH_TOKEN"}) {
		t.Errorf("install hook names %q", got)
	}
	if got := tr.Config.Startup[0].Env; !slices.Equal(got, []string{"SANDBOX_NAME=web", "IS_SANDBOX=1", "SANDBOX_ID=0123456789ab"}) {
		t.Errorf("startup hook env %q", got)
	}
	if !tr.Config.Startup[0].Background || !tr.Config.ImageUser || tr.Config.Shell != "/bin/bash" {
		t.Errorf("config %+v", tr.Config)
	}
	if !slices.Equal(tr.Config.Interactive, []string{"--tui"}) {
		t.Errorf("interactive %q", tr.Config.Interactive)
	}
	if f := tr.Config.Files; len(f) != 2 || f[0].Mode != 0o600 || !f[0].Overwrite || f[1].Overwrite || f[1].Mode != 0 {
		t.Errorf("files %+v", f)
	}
	// Credentials: one binding for each phase, with the owner.
	var creds []string
	for _, b := range tr.Credentials {
		creds = append(creds, b.Service+"/"+b.Phase+"/"+b.Kit)
		if len(b.Credential.Phase) != 1 || b.Credential.Phase[0] != b.Phase {
			t.Errorf("binding %+v has the phases %q", b, b.Credential.Phase)
		}
	}
	slices.Sort(creds)
	if want := []string{"github/install/" + agentRef, "github/runtime/" + agentRef, "npm/runtime/" + toolsMixinRef}; !slices.Equal(creds, want) {
		t.Errorf("credentials %q, want %q", creds, want)
	}
	// Storage and ports.
	if v := tr.Volumes; len(v) != 1 || v[0].Path != "/data" || v[0].SizeBytes != 3<<29 || v[0].Mode != 0o750 || !v[0].HasMode || v[0].Kit != agentRef {
		t.Errorf("volumes %+v", v)
	}
	if m := tr.HostMounts; len(m) != 1 || m[0].Path != "/cache" || m[0].Kit != toolsMixinRef || m[0].Mode != 0o700 {
		t.Errorf("host mounts %+v", m)
	}
	if p := tr.HostPorts; len(p) != 1 || p[0] != (HostPortRequest{Host: 5432, Container: 5432, Transport: "tcp", Family: "ipv4"}) {
		t.Errorf("host ports %+v", p)
	}
	if p := tr.Ports; len(p) != 1 || p[0] != (PortRequest{Name: "http", Container: 8080, Transport: "tcp", Family: "ipv4"}) {
		t.Errorf("ports %+v", p)
	}
	if r := tr.Resources; r == nil || r.CPU != 2 || r.MemoryBytes != 4<<30 {
		t.Errorf("resources %+v", r)
	}
	if g := tr.SSHAgents; len(g) != 1 || g[0].Phase != PhaseRuntime || g[0].Unrestricted || !slices.Equal(g[0].Sign, []string{"git"}) {
		t.Errorf("SSH agents %+v", g)
	}
	if !tr.Sbx || !tr.LongRunning || tr.Privileged {
		t.Errorf("flags %+v", tr)
	}
	// The default confinement.
	if c := tr.Config.Confine; c.Seccomp != guestproto.KitSeccompDefault || c.PIDNS != guestproto.KitPIDNSChild || len(c.Caps) != len(defaultCaps) || len(c.Devices) != 0 {
		t.Errorf("confine %+v", c)
	}
	// The network: the bound narrows only api.github.com, which no
	// unbounded entry allows.
	if got := tr.Network.Runtime.HTTPOnly; !slices.Equal(got, []string{"api.github.com"}) {
		t.Errorf("HTTPOnly %q", got)
	}
	for _, ph := range []NetworkPhase{tr.Network.Install, tr.Network.Runtime} {
		for _, r := range ph.Rules {
			if r.Source != policy.SourceKit || r.Sandbox != "web" || !strings.HasPrefix(r.ID, "k-") || r.ID != KitRuleID(r) {
				t.Errorf("rule %+v", r)
			}
		}
	}
}

func TestTranslateDockerValues(t *testing.T) {
	withClaims(t, planClaims...)
	src, refs := goldenDocker(t)
	c := composeKits(t, src, refs)
	tr, err := Translate(c, goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	var users []string
	for _, h := range append(slices.Clone(tr.Config.Install), tr.Config.Startup...) {
		users = append(users, h.User)
	}
	if want := []string{"root", "root", "agent", "agent"}; !slices.Equal(users, want) {
		t.Errorf("hook users %q, want %q", users, want)
	}
	if tr.Config.ImageUser || tr.Config.Shell != "" || tr.Config.RuntimeEnv != nil {
		t.Errorf("config without sbx@1: %+v", tr.Config)
	}
	conf := tr.Config.Confine
	if conf.Seccomp != guestproto.KitSeccompOff || conf.PIDNS != guestproto.KitPIDNSInitial ||
		!slices.Equal(conf.Devices, []string{"/dev/fuse"}) || len(conf.Caps) != len(allCaps) || !slices.Contains(conf.Caps, "CAP_SYS_ADMIN") {
		t.Errorf("confine %+v", conf)
	}
	if tr.Dockerd == nil || tr.Dockerd.AutoStart || !tr.Privileged || !tr.GuestPID || !tr.Fuse || !tr.AutoRestart {
		t.Errorf("flags %+v", tr)
	}
	if tr.Clipboard == nil || tr.Clipboard.Read == nil {
		t.Errorf("clipboard %+v", tr.Clipboard)
	}
	// The kit pattern * allows all hosts, which is ** in Sandpit. A deny
	// rule can name a range.
	want := map[policy.KitPhase][]string{
		policy.KitPhaseInstall: {"allow network **"},
		policy.KitPhaseRuntime: {"allow network pypi.org", "allow network files.pythonhosted.org:443", "deny network 10.0.0.0/8"},
	}
	for ph, rules := range map[policy.KitPhase][]policy.Rule{policy.KitPhaseInstall: tr.Network.Install.Rules, policy.KitPhaseRuntime: tr.Network.Runtime.Rules} {
		var got []string
		for _, r := range rules {
			got = append(got, string(r.Action)+" "+string(r.Kind)+" "+strings.Join(r.Hosts, ","))
			if r.KitPhase != ph {
				t.Errorf("rule %+v is in the wrong phase", r)
			}
		}
		if !slices.Equal(got, want[ph]) {
			t.Errorf("%s rules %q, want %q", ph, got, want[ph])
		}
	}
}

// TestKitRuleIDMatchesPolicy checks KitRuleID against the canonical text
// of the policy engine (internal/policy rule_test.go).
func TestKitRuleIDMatchesPolicy(t *testing.T) {
	sum := sha256.Sum256([]byte("allow network\nhosts: registry.npmjs.org\nmethods: \npaths: \nsandbox: web\nsource: kit\nkit_phase: install"))
	want := "k-" + hex.EncodeToString(sum[:4])
	r := policy.Rule{Action: policy.Allow, Kind: policy.KindNetwork, Hosts: []string{"registry.npmjs.org"}, Sandbox: "web", Source: policy.SourceKit, KitPhase: policy.KitPhaseInstall}
	if got := KitRuleID(r); got != want {
		t.Fatalf("KitRuleID = %s, want %s", got, want)
	}
	// The order of the hosts, the methods and the paths does not change
	// the ID, and ANY is the same as no methods.
	a := policy.Rule{Action: policy.Allow, Kind: policy.KindHTTP, Hosts: []string{"b.example", "a.example"}, Methods: []string{"POST", "GET"}, Paths: []string{"/z", "/a"}, Sandbox: "web", KitPhase: policy.KitPhaseRuntime}
	b := policy.Rule{Action: policy.Allow, Kind: policy.KindHTTP, Hosts: []string{"a.example", "b.example", "a.example"}, Methods: []string{"GET", "POST"}, Paths: []string{"/a", "/z"}, Sandbox: "web", KitPhase: policy.KitPhaseRuntime}
	if KitRuleID(a) != KitRuleID(b) {
		t.Error("the order changes the ID")
	}
	any1 := policy.Rule{Action: policy.Allow, Kind: policy.KindHTTP, Hosts: []string{"a.example"}, Methods: []string{"ANY"}, Sandbox: "web", KitPhase: policy.KitPhaseRuntime}
	any2 := any1
	any2.Methods = nil
	if KitRuleID(any1) != KitRuleID(any2) {
		t.Error("ANY and no methods have different IDs")
	}
	other := any2
	other.KitPhase = policy.KitPhaseInstall
	if KitRuleID(other) == KitRuleID(any2) {
		t.Error("the phase does not change the ID")
	}
}

func entry(hosts ...string) spec.NetworkEntry { return spec.NetworkEntry{Hosts: hosts} }

func bounded(methods, paths []string, hosts ...string) spec.NetworkEntry {
	return spec.NetworkEntry{Hosts: hosts, Methods: methods, Paths: paths}
}

func TestTranslateNetwork(t *testing.T) {
	many := make([]string, maxRuleHosts+3)
	for i := range many {
		many[i] = "h" + strconv.Itoa(i) + ".example"
	}
	tests := []struct {
		name     string
		rules    spec.NetworkRulesV2
		want     []string // action kind hosts | methods | paths
		httpOnly []string
		err      string
	}{
		{name: "star is all hosts", rules: spec.NetworkRulesV2{Allow: []spec.NetworkEntry{entry("*"), entry("*:443")}},
			want: []string{"allow network ** |  | ", "allow network **:443 |  | "}},
		{name: "duplicate entries", rules: spec.NetworkRulesV2{Allow: []spec.NetworkEntry{entry("A.Example"), entry("a.example")}},
			want: []string{"allow network a.example |  | "}},
		{name: "bounded host", rules: spec.NetworkRulesV2{Allow: []spec.NetworkEntry{bounded([]string{"GET", "HEAD"}, []string{"/v1/**", "/a/"}, "api.example")}},
			want:     []string{"allow network api.example |  | ", "allow http api.example | GET,HEAD | /a,/v1/**"},
			httpOnly: []string{"api.example"}},
		{name: "bounded host with ANY", rules: spec.NetworkRulesV2{Allow: []spec.NetworkEntry{bounded([]string{"ANY"}, []string{"/v1/**"}, "api.example")}},
			want:     []string{"allow network api.example |  | ", "allow http api.example |  | /v1/**"},
			httpOnly: []string{"api.example"}},
		{name: "bound under an unbounded wildcard", rules: spec.NetworkRulesV2{Allow: []spec.NetworkEntry{entry("**"), bounded([]string{"GET"}, nil, "api.example")}},
			want: []string{"allow network ** |  | "}},
		{name: "bound under the same host", rules: spec.NetworkRulesV2{Allow: []spec.NetworkEntry{entry("api.example"), bounded([]string{"GET"}, nil, "api.example:443")}},
			want: []string{"allow network api.example |  | "}},
		{name: "bound under a one-level wildcard", rules: spec.NetworkRulesV2{Allow: []spec.NetworkEntry{entry("*.example"), bounded([]string{"GET"}, nil, "api.example", "a.b.example")}},
			want:     []string{"allow network *.example |  | ", "allow network a.b.example |  | ", "allow http a.b.example | GET | "},
			httpOnly: []string{"a.b.example"}},
		{name: "bound under a deep wildcard", rules: spec.NetworkRulesV2{Allow: []spec.NetworkEntry{entry("**.example"), bounded([]string{"GET"}, nil, "a.b.example")}},
			want: []string{"allow network **.example |  | "}},
		{name: "bound under a wildcard on one port", rules: spec.NetworkRulesV2{Allow: []spec.NetworkEntry{entry("*.example:443"), bounded([]string{"GET"}, nil, "api.example:443", "web.example")}},
			want:     []string{"allow network *.example:443 |  | ", "allow network web.example |  | ", "allow http web.example | GET | "},
			httpOnly: []string{"web.example"}},
		{name: "bound on another port", rules: spec.NetworkRulesV2{Allow: []spec.NetworkEntry{entry("api.example:443"), bounded([]string{"GET"}, nil, "api.example")}},
			want:     []string{"allow network api.example:443 |  | ", "allow network api.example |  | ", "allow http api.example | GET | "},
			httpOnly: []string{"api.example"}},
		{name: "deny entries", rules: spec.NetworkRulesV2{Deny: []spec.NetworkEntry{entry("10.0.0.0/8", "bad.example"), bounded([]string{"DELETE"}, nil, "*.example"), entry("registry.sandpit.internal")}},
			want: []string{"deny network 10.0.0.0/8,bad.example |  | ", "deny http *.example | DELETE | ", "deny network registry.sandpit.internal |  | "}},
		{name: "hosts in parts", rules: spec.NetworkRulesV2{Allow: []spec.NetworkEntry{entry(many...)}}},
		{name: "IP allow", rules: spec.NetworkRulesV2{Allow: []spec.NetworkEntry{entry("1.2.3.4")}}, err: "IP address"},
		{name: "range allow", rules: spec.NetworkRulesV2{Allow: []spec.NetworkEntry{entry("10.0.0.0/8")}}, err: "IP address"},
		{name: "host service", rules: spec.NetworkRulesV2{Allow: []spec.NetworkEntry{entry("host.sandpit.internal:8080")}}, err: "Sandpit service name"},
		// The policy engine does not let a kit rule open a host service.
		{name: "Docker name of the host", rules: spec.NetworkRulesV2{Allow: []spec.NetworkEntry{entry("Host.docker.internal:8080"), entry("gateway.docker.internal")}},
			want: []string{"allow network host.sandpit.internal:8080 |  | ", "allow network gateway.docker.internal |  | "}},
		{name: "internal wildcard", rules: spec.NetworkRulesV2{Allow: []spec.NetworkEntry{entry("*.sandpit.internal")}}, err: "Sandpit service name"},
		{name: "internal deep wildcard", rules: spec.NetworkRulesV2{Allow: []spec.NetworkEntry{entry("**.internal")}}, err: "Sandpit service name"},
		{name: "mirror", rules: spec.NetworkRulesV2{Allow: []spec.NetworkEntry{entry("registry.sandpit.internal")}}, err: "Sandpit service name"},
		{name: "gateway deny", rules: spec.NetworkRulesV2{Deny: []spec.NetworkEntry{entry("gateway.sandpit.internal")}}, err: "cannot use"},
		{name: "bad pattern", rules: spec.NetworkRulesV2{Allow: []spec.NetworkEntry{entry("a b")}}, err: "cannot use"},
		{name: "bounded wildcard", rules: spec.NetworkRulesV2{Allow: []spec.NetworkEntry{bounded([]string{"GET"}, nil, "*.example")}}, err: "exactly"},
		{name: "bad method", rules: spec.NetworkRulesV2{Allow: []spec.NetworkEntry{bounded([]string{"PROPFIND"}, nil, "a.example")}}, err: "method"},
		{name: "dot segment", rules: spec.NetworkRulesV2{Allow: []spec.NetworkEntry{bounded([]string{"GET"}, []string{"/a/../b"}, "a.example")}}, err: "segment"},
		{name: "query", rules: spec.NetworkRulesV2{Deny: []spec.NetworkEntry{bounded([]string{"GET"}, []string{"/a?b"}, "a.example")}}, err: "query"},
		{name: "partial double star", rules: spec.NetworkRulesV2{Allow: []spec.NetworkEntry{bounded([]string{"GET"}, []string{"/a**"}, "a.example")}}, err: "full segment"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := tc.rules
			plan, err := translateNetwork(&spec.PhasedNetworkV2{Runtime: &r}, "web", nil)
			if tc.err != "" {
				wantReason(t, err, ReasonInvalid, tc.err)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(plan.Install.Rules) != 0 {
				t.Errorf("install rules %+v", plan.Install.Rules)
			}
			if tc.name == "hosts in parts" {
				if n := len(plan.Runtime.Rules); n != 2 || len(plan.Runtime.Rules[0].Hosts) != maxRuleHosts {
					t.Fatalf("%d rules", n)
				}
				return
			}
			var got []string
			for _, r := range plan.Runtime.Rules {
				got = append(got, string(r.Action)+" "+string(r.Kind)+" "+strings.Join(r.Hosts, ",")+" | "+strings.Join(r.Methods, ",")+" | "+strings.Join(r.Paths, ","))
				if r.KitPhase != policy.KitPhaseRuntime || r.ID != KitRuleID(r) {
					t.Errorf("rule %+v", r)
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("rules\n got %q\nwant %q", got, tc.want)
			}
			if !slices.Equal(plan.Runtime.HTTPOnly, tc.httpOnly) {
				t.Errorf("HTTPOnly %q, want %q", plan.Runtime.HTTPOnly, tc.httpOnly)
			}
		})
	}
}

func TestTranslateNetworkPaths(t *testing.T) {
	paths := make([]string, maxRulePaths+1)
	for i := range paths {
		paths[i] = "/p" + strings.Repeat("a", i)
	}
	plan, err := translateNetwork(&spec.PhasedNetworkV2{Install: &spec.NetworkRulesV2{Allow: []spec.NetworkEntry{bounded([]string{"GET"}, paths, "a.example")}}}, "web", nil)
	if err != nil {
		t.Fatal(err)
	}
	// One network rule, and two HTTP rules for the paths.
	if n := len(plan.Install.Rules); n != 3 {
		t.Fatalf("%d rules", n)
	}
	if n := len(plan.Install.Rules[1].Paths) + len(plan.Install.Rules[2].Paths); n != len(paths) {
		t.Errorf("%d paths", n)
	}
}

func TestHookUser(t *testing.T) {
	for _, tc := range []struct{ in, def, want string }{
		{"", guestproto.KitUserRoot, guestproto.KitUserRoot},
		{"", guestproto.KitUserImage, guestproto.KitUserImage},
		{"0", guestproto.KitUserAgent, guestproto.KitUserRoot},
		{"root", guestproto.KitUserAgent, guestproto.KitUserRoot},
		{"1000", guestproto.KitUserRoot, guestproto.KitUserAgent},
		{"agent", guestproto.KitUserRoot, guestproto.KitUserAgent},
	} {
		got, err := hookUser(tc.in, tc.def, nil)
		if err != nil || got != tc.want {
			t.Errorf("hookUser(%q, %q) = %q, %v; want %q", tc.in, tc.def, got, err, tc.want)
		}
	}
	for _, in := range []string{"daemon", "1001", "Root", " 0", "0:0"} {
		if _, err := hookUser(in, "", nil); err == nil {
			t.Errorf("hookUser(%q) accepts the user", in)
		}
	}
}

func TestKitFile(t *testing.T) {
	no := false
	tests := []struct {
		name string
		f    spec.File
		want guestproto.KitFile
		err  string
	}{
		{"plain", spec.File{Path: "/home/agent/a", Content: "x"}, guestproto.KitFile{Path: "/home/agent/a", Content: []byte("x"), Overwrite: true}, ""},
		{"mode and no overwrite", spec.File{Path: "/etc//a/", Content: "x", Mode: "0640", Overwrite: &no}, guestproto.KitFile{Path: "/etc/a", Content: []byte("x"), Mode: 0o640}, ""},
		{"setuid", spec.File{Path: "/usr/bin/x", Mode: "4755"}, guestproto.KitFile{}, "setuid"},
		{"setgid", spec.File{Path: "/usr/bin/x", Mode: "2755"}, guestproto.KitFile{}, "setuid"},
		{"sticky", spec.File{Path: "/tmp/x", Mode: "1777"}, guestproto.KitFile{}, "sticky"},
		{"bad mode", spec.File{Path: "/tmp/x", Mode: "0999"}, guestproto.KitFile{}, "octal"},
		{"relative", spec.File{Path: "a/b"}, guestproto.KitFile{}, "absolute"},
		{"root", spec.File{Path: "/"}, guestproto.KitFile{}, "is /"},
		{"kit folder", spec.File{Path: "/run/sandpit-kit/creds"}, guestproto.KitFile{}, "system path"},
		{"covers a system path", spec.File{Path: "/run"}, guestproto.KitFile{}, "system path"},
		{"resolv.conf", spec.File{Path: "/etc/resolv.conf"}, guestproto.KitFile{}, "system path"},
		{"proc", spec.File{Path: "/proc/1/x"}, guestproto.KitFile{}, "system path"},
		{"too large", spec.File{Path: "/a", Content: strings.Repeat("x", MaxFileBytes+1)}, guestproto.KitFile{}, "limit"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := kitFile(tc.f)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("error %v, want %q", err, tc.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.Path != tc.want.Path || !bytes.Equal(got.Content, tc.want.Content) || got.Mode != tc.want.Mode || got.Overwrite != tc.want.Overwrite {
				t.Errorf("kitFile = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestParseSize(t *testing.T) {
	for in, want := range map[string]int64{
		"10": 10, "512m": 512 << 20, "2g": 2 << 30, "1gib": 1 << 30, "1GiB": 1 << 30, "1 GB": 1 << 30,
		"1.5k": 1536, "0.1k": 103, "1t": 1 << 40, "0": 0, "4096M": 4 << 30,
	} {
		got, err := parseSize(in)
		if err != nil || got != want {
			t.Errorf("parseSize(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "huge", "1x", "-1", "1.k", "99999999999t", strings.Repeat("9", 70), "1e3"} {
		if got, err := parseSize(in); err == nil {
			t.Errorf("parseSize(%q) = %d", in, got)
		}
	}
}

func TestParseMode(t *testing.T) {
	for in, want := range map[string]uint32{"755": 0o755, "0644": 0o644, "1777": 0o1777, "7777": 0o7777} {
		if got, err := parseMode(in); err != nil || got != want {
			t.Errorf("parseMode(%q) = %o, %v", in, got, err)
		}
	}
	for _, in := range []string{"", "7", "77", "08", "17777", "rwx", "+755"} {
		if _, err := parseMode(in); err == nil {
			t.Errorf("parseMode(%q) accepts the mode", in)
		}
	}
}

func TestOneValueFormat(t *testing.T) {
	for f, want := range map[string]bool{
		"%s": true, "Bearer %s": true, "100%% %s": true, "%s%s": false, "%d": false, "Bearer": false, "%": false, "%s %": false, "%q %s": false,
	} {
		if got := oneValueFormat(f); got != want {
			t.Errorf("oneValueFormat(%q) = %v", f, got)
		}
	}
}

func TestCheckCredential(t *testing.T) {
	key := func(inj ...spec.Inject) spec.Credential {
		return spec.Credential{Service: "svc", Phase: spec.Phases{"runtime"}, APIKey: &spec.APIKey{Name: "TOKEN", Inject: inj}}
	}
	tests := []struct {
		name string
		cr   spec.Credential
		err  string
	}{
		{"header", key(spec.Inject{Domain: "a.example", Header: "Authorization", Format: "Bearer %s"}), ""},
		{"basic", key(spec.Inject{Domain: "a.example", Scheme: "basic", Username: "x"}), ""},
		{"no presentation", key(spec.Inject{Domain: "a.example"}), "no header"},
		{"scheme and header", key(spec.Inject{Domain: "a.example", Scheme: "basic", Header: "X"}), "scheme and a header"},
		{"unknown scheme", key(spec.Inject{Domain: "a.example", Scheme: "digest"}), "basic"},
		{"username without scheme", key(spec.Inject{Domain: "a.example", Header: "X", Username: "u"}), "username"},
		{"bad header", key(spec.Inject{Domain: "a.example", Header: "X Y"}), "header name"},
		{"two values", key(spec.Inject{Domain: "a.example", Header: "X", Format: "%s:%s"}), "exactly one"},
		{"bad env name", spec.Credential{Service: "svc", APIKey: &spec.APIKey{Name: "1A"}}, "environment"},
		{"credential file", spec.Credential{Service: "svc", OAuth: &spec.OAuth{CredentialFile: &spec.CredentialFile{Path: "/home/agent/.creds.json"}}}, ""},
		{"credential file in the home folder", spec.Credential{Service: "svc", OAuth: &spec.OAuth{CredentialFile: &spec.CredentialFile{Path: "~/.config/tool/credentials.json"}}}, ""},
		{"credential file above the home folder", spec.Credential{Service: "svc", OAuth: &spec.OAuth{CredentialFile: &spec.CredentialFile{Path: "~/../x"}}}, "home folder"},
		{"credential file is the home folder", spec.Credential{Service: "svc", OAuth: &spec.OAuth{CredentialFile: &spec.CredentialFile{Path: "~/"}}}, "home folder"},
		{"credential file of another user", spec.Credential{Service: "svc", OAuth: &spec.OAuth{CredentialFile: &spec.CredentialFile{Path: "~root/x"}}}, "absolute"},
		{"relative credential file", spec.Credential{Service: "svc", OAuth: &spec.OAuth{CredentialFile: &spec.CredentialFile{Path: "creds.json"}}}, "absolute"},
		{"credential file in the kit folder", spec.Credential{Service: "svc", OAuth: &spec.OAuth{CredentialFile: &spec.CredentialFile{Path: "/run/sandpit-kit/c"}}}, "system path"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := checkCredential(tc.cr, nil)
			if tc.err == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			wantReason(t, err, ReasonInvalid, tc.err)
		})
	}
}

func TestTranslateCredentialRules(t *testing.T) {
	net := &spec.PhasedNetworkV2{
		Install: &spec.NetworkRulesV2{Allow: []spec.NetworkEntry{entry("*")}},
		Runtime: &spec.NetworkRulesV2{Allow: []spec.NetworkEntry{entry("a.example:443")}},
	}
	cred := func(service string, phases ...string) spec.Capability {
		ph := make([]any, len(phases))
		for i, p := range phases {
			ph[i] = p
		}
		return capability("credential@1", map[string]any{"service": service, "phase": ph,
			"apiKey": map[string]any{"name": "T", "inject": []any{map[string]any{"domain": "a.example", "header": "X"}}}})
	}
	o := owners{credential: map[string]string{"svc\x00install": toolsRef}}
	got, err := translateCredentials([]spec.Capability{cred("svc", "install", "runtime")}, net, o, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Kit != toolsRef || got[1].Kit != "" || !got[0].Required {
		t.Errorf("bindings %+v", got)
	}
	// The domain is not in the runtime allow list.
	other := capability("credential@1", map[string]any{"service": "svc", "phase": "runtime",
		"apiKey": map[string]any{"inject": []any{map[string]any{"domain": "b.example", "header": "X"}}}})
	_, err = translateCredentials([]spec.Capability{other}, net, o, nil)
	wantReason(t, err, ReasonInvalid, "do not allow")
	// One owner for each service and phase.
	_, err = translateCredentials([]spec.Capability{cred("svc", "runtime"), cred("svc", "runtime")}, net, o, nil)
	wantReason(t, err, ReasonInvalid, "one owner")
	// A service that is not a secret name.
	_, err = translateCredentials([]spec.Capability{cred("a/b", "runtime")}, net, o, nil)
	wantReason(t, err, ReasonInvalid, "secret name")
}

func TestMountPath(t *testing.T) {
	for in, want := range map[string]string{"/data/": "/data", "/var/cache//x": "/var/cache/x", "/home/agent/.cache": "/home/agent/.cache"} {
		got, err := mountPath("volume", in, nil)
		if err != nil || got != want {
			t.Errorf("mountPath(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "data", "/", "/dev/shm", "/run", "/etc/hosts", "/.sandpit/x", "/run/sandbox", "/proc"} {
		if _, err := mountPath("volume", in, nil); err == nil {
			t.Errorf("mountPath(%q) accepts the path", in)
		}
	}
}

func TestTranslateStorageRules(t *testing.T) {
	vol := func(p string) spec.Capability { return capability("volume@1", map[string]any{"path": p}) }
	o := owners{hostMount: map[string]string{"/cache": agentRef}, volume: map[string]string{}}
	tests := []struct {
		name string
		caps []spec.Capability
		err  string
	}{
		{"docker store", []spec.Capability{capability("dockerd@1", nil), vol("/var/lib/docker/volumes")}, "overlap"},
		{"docker store parent", []spec.Capability{capability("dockerd@1", nil), vol("/var/lib")}, "overlap"},
		{"host mount without owner", []spec.Capability{capability("host-mount@1", map[string]any{"path": "/other"})}, "no kit owns"},
		{"same path", []spec.Capability{vol("/a"), vol("/a/")}, "two mounts"},
		{"bad size", []spec.Capability{capability("volume@1", map[string]any{"path": "/a", "size": "lots"})}, "size"},
		{"bad mode", []spec.Capability{capability("volume@1", map[string]any{"path": "/a", "mode": "9"})}, "mode"},
		{"system path", []spec.Capability{vol("/dev/shm")}, "system path"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := translateStorage(&Translation{}, tc.caps, o, nil)
			wantReason(t, err, ReasonInvalid, tc.err)
		})
	}
	var caps []spec.Capability
	for i := range MaxKitMounts + 1 {
		caps = append(caps, vol("/v/"+strings.Repeat("x", i+1)))
	}
	wantReason(t, translateStorage(&Translation{}, caps, o, nil), ReasonTooLarge)
	tr := &Translation{}
	if err := translateStorage(tr, []spec.Capability{capability("host-mount@1", map[string]any{"path": "/cache/"}), capability("volume@1", map[string]any{"path": "/t", "tmpfs": true, "size": "64m"})}, o, nil); err != nil {
		t.Fatal(err)
	}
	if len(tr.HostMounts) != 1 || tr.HostMounts[0].Kit != agentRef || len(tr.Volumes) != 1 || !tr.Volumes[0].Tmpfs || tr.Volumes[0].SizeBytes != 64<<20 {
		t.Errorf("translation %+v %+v", tr.HostMounts, tr.Volumes)
	}
}

func TestTranslateOptionsAndConfig(t *testing.T) {
	withClaims(t, planClaims...)
	src, refs := goldenDocker(t)
	c := composeKits(t, src, refs)
	for _, tc := range []struct {
		name string
		o    TranslateOptions
		err  string
	}{
		{"no sandbox", TranslateOptions{}, "sandbox name"},
		{"reserved name", TranslateOptions{Sandbox: "default"}, "sandbox name"},
		{"bad name", TranslateOptions{Sandbox: "-web"}, "sandbox name"},
		{"bad ID", TranslateOptions{Sandbox: "web", SandboxID: "XYZ"}, "sandbox ID"},
		{"relative workspace", TranslateOptions{Sandbox: "web", WorkspaceDir: "work"}, "workspace"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Translate(c, tc.o)
			wantReason(t, err, ReasonInvalid, tc.err)
		})
	}
	_, err := Translate(nil, goldenOptions())
	wantReason(t, err, ReasonInvalid, "no composition")
}

func TestTranslateRefusals(t *testing.T) {
	withClaims(t, planClaims...)
	tests := []struct {
		name string
		caps []spec.Capability
		err  string
	}{
		{"hook user", []spec.Capability{capability("lifecycle@1", map[string]any{
			"install": []any{map[string]any{"command": "x", "user": "daemon"}}})}, "users that Sandpit can run"},
		{"setuid file", []spec.Capability{capability("lifecycle@1", map[string]any{
			"files": []any{map[string]any{"path": "/usr/local/bin/x", "content": "x", "mode": "4755"}}})}, "setuid"},
		{"file in a system path", []spec.Capability{capability("lifecycle@1", map[string]any{
			"files": []any{map[string]any{"path": "/run/sandpit/x", "content": "x"}}})}, "system path"},
		{"fuse config", []spec.Capability{capability("fuse@1", map[string]any{"x": 1})}, "no config"},
		{"volume in /dev", []spec.Capability{capability("volume@1", map[string]any{"path": "/dev/x"})}, "system path"},
		{"skill folder", []spec.Capability{capability("agent-skills@1", map[string]any{"path": "/run/sandpit-kit/skills", "mode": "readonly"})}, "system path"},
		{"allow an IP", []spec.Capability{capability("network-policy@1", map[string]any{
			"runtime": map[string]any{"allow": []any{"192.168.1.1"}}})}, "IP address"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			src := newMemSource()
			src.add(t, agentRef, kitSpec{desc: workload(tc.caps...)})
			c := composeKits(t, src, []RefArgs{{Ref: agentRef}})
			_, err := Translate(c, goldenOptions())
			wantReason(t, err, ReasonInvalid, tc.err)
		})
	}
}

func TestTranslateRedaction(t *testing.T) {
	withClaims(t, planClaims...)
	w := workload(capability("lifecycle@1", map[string]any{
		"install": []any{map[string]any{"command": "x", "user": "${{ kit.args.token }}", "description": "uses ${{ kit.args.token }}"}},
	}))
	w.Args = map[string]spec.Arg{"token": {Required: true}}
	src := newMemSource()
	src.add(t, agentRef, kitSpec{desc: w})
	c := composeKits(t, src, []RefArgs{{Ref: agentRef, Args: map[string]string{"token": secret}}})
	_, err := Translate(c, goldenOptions())
	wantReason(t, err, ReasonInvalid, "<value>")
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("the error repeats the argument value: %v", err)
	}

	// The hook name does not hold the value either.
	w = workload(capability("lifecycle@1", map[string]any{
		"install": []any{map[string]any{"command": "x", "description": "uses ${{ kit.args.token }}", "env": []any{"KIT_TOKEN"}}},
	}))
	w.Args = map[string]spec.Arg{"token": {Required: true, Env: "KIT_TOKEN"}}
	src = newMemSource()
	src.add(t, agentRef, kitSpec{desc: w})
	c = composeKits(t, src, []RefArgs{{Ref: agentRef, Args: map[string]string{"token": secret}}})
	tr, err := Translate(c, goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	h := tr.Config.Install[0]
	if strings.Contains(h.Name, secret) || h.Name != "install hook 0: uses <value>" {
		t.Errorf("hook name %q", h.Name)
	}
	// The hook gets the value that it declares.
	if !slices.Equal(h.Env, []string{"KIT_TOKEN=" + secret}) {
		t.Errorf("hook env %q", h.Env)
	}
	p, err := NewPlan(PlanInput{Composition: c})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(mustJSON(t, p)), secret) {
		t.Error("the plan holds the argument value")
	}
}

// TestTranslateRedactionLongValue checks that an error does not show a
// part of a long argument value: an error cuts a value that it quotes,
// and the cut part does not match the value any more.
func TestTranslateRedactionLongValue(t *testing.T) {
	withClaims(t, planClaims...)
	long := secret + strings.Repeat("x", 2*maxClip) + "\t" + secret
	for name, caps := range map[string][]spec.Capability{
		"hook user": {capability("lifecycle@1", map[string]any{
			"install": []any{map[string]any{"command": "x", "user": "${{ kit.args.token }}"}}})},
		"volume path": {capability("volume@1", map[string]any{"path": "/dev/${{ kit.args.token }}"})},
		"deny host":   {capability("network-policy@2", map[string]any{"runtime": map[string]any{"deny": []any{"${{ kit.args.token }}.example"}}})},
	} {
		t.Run(name, func(t *testing.T) {
			w := workload(caps...)
			w.Args = map[string]spec.Arg{"token": {Required: true}}
			src := newMemSource()
			src.add(t, agentRef, kitSpec{desc: w})
			c, err := Compose(t.Context(), []RefArgs{{Ref: agentRef, Args: map[string]string{"token": long}}}, ComposeOptions{Source: src})
			if err != nil {
				t.Skipf("the library refuses the value: %v", err)
			}
			_, err = Translate(c, goldenOptions())
			if err == nil {
				t.Fatal("Translate accepts the kit")
			}
			if strings.Contains(err.Error(), secret[:6]) || strings.Contains(err.Error(), "xxxx") {
				t.Fatalf("the error shows a part of the argument value: %v", err)
			}
		})
	}
}

func TestTranslateSkillPaths(t *testing.T) {
	for name, caps := range map[string][]spec.Capability{
		"relative skill folder":   {capability("agent-skills@1", map[string]any{"path": "skills", "mode": "readonly"})},
		"skill folder over /run":  {capability("agent-skills@1", map[string]any{"path": "/run", "mode": "readonly"})},
		"relative skill":          {capability("agent-skill@1", map[string]any{"path": "skills/x"})},
		"skill in the kit folder": {capability("agent-skill@1", map[string]any{"path": "/run/sandpit-kit/x"})},
	} {
		t.Run(name, func(t *testing.T) {
			wantReason(t, translateAgent(&Translation{}, caps, nil), ReasonInvalid)
		})
	}
	tr := &Translation{}
	ok := []spec.Capability{
		capability("agent-skills@1", map[string]any{"path": "/home/agent/.config/tool/skills", "mode": "readonly"}),
		capability("agent-skill@1", map[string]any{"path": "/usr/share/skills/review"}),
	}
	if err := translateAgent(tr, ok, nil); err != nil {
		t.Fatal(err)
	}
	if len(tr.AgentSkills) != 1 || len(tr.SkillBundles) != 1 {
		t.Errorf("skills %+v %+v", tr.AgentSkills, tr.SkillBundles)
	}
}

func TestInternalHost(t *testing.T) {
	for host, want := range map[string]bool{
		"sandpit.internal": true, "host.sandpit.internal:1": true, "mcp.sandpit.internal": true, "*.sandpit.internal": true,
		"**.sandpit.internal": true, "*.internal": true, "**.internal": true, "**": false, "internal.example": false,
		"sandpit.internal.example": false, "*.example": false,
	} {
		p, err := policy.ParsePattern(host)
		if err != nil {
			t.Fatalf("ParsePattern(%q): %v", host, err)
		}
		if got := internalHost(p); got != want {
			t.Errorf("internalHost(%q) = %v", host, got)
		}
	}
}
