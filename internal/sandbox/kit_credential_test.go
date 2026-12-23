package sandbox

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/docker/sandbox-kit-spec/v3/spec"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/mutate"

	"github.com/itbm-labs/sandpit/internal/approvals"
	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/secrets"
)

const (
	// realKitInstall and realKitRun are the values of the test kit
	// credentials.
	realKitInstall = "kit-REAL-install-0123456789"
	realKitRun     = "kit-REAL-runtime-0123456789"
)

// credNetCap returns a network-policy@2 request for the hosts of the test
// kit credentials.
func credNetCap(t *testing.T) spec.Capability {
	t.Helper()
	c := kitCap(t, "network-policy@2", false)
	c.Config = map[string]any{
		"install": map[string]any{"allow": []any{"dl.example.com"}},
		"runtime": map[string]any{"allow": []any{"api.example.com", "up.example.com"}},
	}
	return c
}

// credCap returns a credential@1 request.
func credCap(t *testing.T, optional bool, c spec.Credential) spec.Capability {
	t.Helper()
	out, err := spec.CapabilityWithConfig(kitCap(t, "credential@1", optional), c)
	if err != nil {
		t.Fatal(err)
	}
	return *out
}

// credKitCaps returns the capabilities of the test credential kit:
//
//   - acme-install: install phase, INSTALL_TOKEN, header X-Dl-Key for
//     dl.example.com.
//   - acme-run: runtime phase, ACME_TOKEN, Authorization: Bearer for
//     api.example.com.
//   - acme-opt: optional, runtime phase, OPT_TOKEN, header X-Opt for
//     up.example.com.
//   - an install hook and a startup hook that declare all three
//     variables.
func credKitCaps(t *testing.T) []spec.Capability {
	t.Helper()
	vars := []string{"INSTALL_TOKEN", "ACME_TOKEN", "OPT_TOKEN"}
	return []spec.Capability{
		credNetCap(t),
		credCap(t, false, spec.Credential{Service: "acme-install", Phase: spec.Phases{"install"}, APIKey: &spec.APIKey{
			Name: "INSTALL_TOKEN", ProxyManaged: true, Inject: []spec.Inject{{Domain: "dl.example.com", Header: "X-Dl-Key"}},
		}}),
		credCap(t, false, spec.Credential{Service: "acme-run", Phase: spec.Phases{"runtime"}, APIKey: &spec.APIKey{
			Name: "ACME_TOKEN", ProxyManaged: true, Inject: []spec.Inject{{Domain: "api.example.com", Header: "Authorization", Format: "Bearer %s"}},
		}}),
		credCap(t, true, spec.Credential{Service: "acme-opt", Phase: spec.Phases{"runtime"}, APIKey: &spec.APIKey{
			Name: "OPT_TOKEN", Inject: []spec.Inject{{Domain: "up.example.com", Header: "X-Opt"}},
		}}),
		lifecycleCap(t, spec.Lifecycle{
			Install: []spec.InstallHook{{Command: spec.CommandLine{"/bin/true"}, Env: vars}},
			Startup: []spec.StartupHook{{Command: spec.CommandLine{"/bin/true"}, Env: vars}},
		}),
	}
}

// kitEntry returns the entry of the sandbox name.
func kitEntry(te *testEnv, name string) *entry {
	te.t.Helper()
	e, xerr := te.mi.lookup(name)
	if xerr != nil {
		te.t.Fatal(xerr)
	}
	return e
}

// kitCreds returns a copy of the credential state of the sandbox name. The
// copy shares the activation of the kit bindings.
func kitCreds(te *testEnv, name string) *credentials.Sandbox {
	te.t.Helper()
	e := kitEntry(te, name)
	te.mi.mu.Lock()
	defer te.mi.mu.Unlock()
	if e.sb.Creds == nil {
		return nil
	}
	return &credentials.Sandbox{Name: e.sb.Creds.Name, Bindings: slices.Clone(e.sb.Creds.Bindings)}
}

// envOf returns the value of name in NAME=VALUE items.
func envOf(items []string, name string) (string, bool) {
	for _, it := range items {
		if v, ok := strings.CutPrefix(it, name+"="); ok {
			return v, true
		}
	}
	return "", false
}

// TestKitCredentialStart checks the credentials of a kit sandbox through
// its create, its starts and its stops.
func TestKitCredentialStart(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	ref := writeRuntimeKitLayout(t, nil, credKitCaps(t)...)
	grantKit(te, ref)

	// The create works with no secret, and warns.
	sb := te.create(CreateRequest{Agent: "shell", Name: "credbox", Kits: []kits.RefArgs{{Ref: ref}}})
	for _, s := range []string{
		"acme-install has no secret. The sandbox cannot start without it. Set it with: sandpit secret set acme-install --sandbox credbox",
		"acme-opt has no secret. It is optional",
	} {
		if !slices.ContainsFunc(sb.Warnings, func(w string) bool { return strings.Contains(w, s) }) {
			t.Errorf("no create warning %q in %q", s, sb.Warnings)
		}
	}

	// A start with no secret for a required credential fails.
	type phaseState struct{ install, run, opt bool }
	var mu sync.Mutex
	var atInstall *phaseState
	g := te.setKitGuest(sb.ID, func(op string) guestproto.Response {
		if op == guestproto.OpKitInstall {
			if gsb := te.gw.sandbox(sb.ID); gsb != nil && gsb.Creds != nil {
				mu.Lock()
				atInstall = &phaseState{gsb.Creds.KitActive("acme-install"), gsb.Creds.KitActive("acme-run"), gsb.Creds.KitActive("acme-opt")}
				mu.Unlock()
			}
		}
		return guestproto.Response{OK: true}
	})
	op, err := te.m.Start(bg, "credbox")
	xerr := te.wantOpFailed(op, err, CodeConflict, ReasonKitCredentialMissing)
	if !strings.Contains(xerr.Message, "acme-install") || !strings.Contains(xerr.Hint, "sandpit secret set acme-install --sandbox credbox") {
		t.Fatalf("start with no secret: %+v", xerr)
	}
	if n := len(g.ops(guestproto.OpKitInstall)); n != 0 {
		t.Errorf("the install ran %d times with no secret", n)
	}

	// With the secrets of the required credentials, the start works.
	for svc, v := range map[string]string{"acme-install": realKitInstall, "acme-run": realKitRun} {
		if err := te.sec.Set(secrets.ScopeGlobal, svc, []byte(v)); err != nil {
			t.Fatal(err)
		}
	}
	te.mustOp(te.m.Start(bg, "credbox"))
	creds := kitCreds(te, "credbox")
	phInstall, _ := creds.KitPlaceholder("acme-install")
	phRun, _ := creds.KitPlaceholder("acme-run")
	phOpt, okOpt := creds.KitPlaceholder("acme-opt")
	if phInstall == "" || phRun == "" || !okOpt || phInstall == phRun {
		t.Fatalf("placeholders %q %q %q", phInstall, phRun, phOpt)
	}

	// The install phase had only the install credential.
	mu.Lock()
	if atInstall == nil || *atInstall != (phaseState{install: true}) {
		t.Errorf("activation in the install phase: %+v", atInstall)
	}
	mu.Unlock()
	// The runtime phase has only the runtime credential with a secret.
	gsb := te.gw.sandbox(sb.ID)
	if gsb == nil || gsb.Creds == nil {
		t.Fatal("the gateway has no credential state")
	}
	if gsb.Creds.KitActive("acme-install") || !gsb.Creds.KitActive("acme-run") || gsb.Creds.KitActive("acme-opt") {
		t.Errorf("runtime activation: install %v, run %v, opt %v",
			gsb.Creds.KitActive("acme-install"), gsb.Creds.KitActive("acme-run"), gsb.Creds.KitActive("acme-opt"))
	}

	// The guest config has the placeholders in the right places, and no
	// value.
	kc := te.drv.spec(sb.ID).Guest.Kit
	if kc == nil || len(kc.Install) != 1 || len(kc.Startup) != 1 {
		t.Fatalf("guest kit config %+v", kc)
	}
	if v, _ := envOf(kc.Install[0].Env, "INSTALL_TOKEN"); v != phInstall {
		t.Errorf("install hook INSTALL_TOKEN = %q", v)
	}
	for _, n := range []string{"ACME_TOKEN", "OPT_TOKEN"} {
		if _, ok := envOf(kc.Install[0].Env, n); ok {
			t.Errorf("the install hook has %s", n)
		}
	}
	if v, _ := envOf(kc.Startup[0].Env, "ACME_TOKEN"); v != phRun {
		t.Errorf("startup hook ACME_TOKEN = %q", v)
	}
	for _, n := range []string{"INSTALL_TOKEN", "OPT_TOKEN"} {
		if _, ok := envOf(kc.Startup[0].Env, n); ok {
			t.Errorf("the startup hook has %s", n)
		}
	}
	if kc.RuntimeEnv["ACME_TOKEN"] != phRun || len(kc.RuntimeEnv) == 0 {
		t.Errorf("runtime env %q", kc.RuntimeEnv)
	}
	for _, n := range []string{"INSTALL_TOKEN", "OPT_TOKEN"} {
		if _, ok := kc.RuntimeEnv[n]; ok {
			t.Errorf("the runtime env has %s", n)
		}
	}
	raw, _ := json.Marshal(te.drv.spec(sb.ID))
	for _, v := range []string{realKitInstall, realKitRun} {
		if strings.Contains(string(raw), v) {
			t.Errorf("the backend spec has a secret value")
		}
	}
	if w := te.get("credbox").Warnings; !slices.ContainsFunc(w, func(s string) bool {
		return strings.Contains(s, "acme-opt has no secret. It is optional, so the kits start without it")
	}) || slices.ContainsFunc(w, func(s string) bool { return strings.Contains(s, "acme-install has no secret") }) {
		t.Errorf("warnings after the start %q", w)
	}

	// The proxy writes the runtime value, and blocks the install
	// placeholder.
	inj := credentials.NewInjector(te.sec)
	r, _ := http.NewRequest("GET", "https://api.example.com/v1", nil)
	r.Header.Set("Authorization", "Bearer "+phRun)
	if m, err := inj.Prepare(r, gsb.Creds, "api.example.com:443", true); m != nil || err != nil {
		t.Fatalf("Prepare: %+v, %v", m, err)
	}
	if r.Header.Get("Authorization") != "Bearer "+realKitRun {
		t.Error("the proxy did not write the runtime value")
	}
	r, _ = http.NewRequest("GET", "https://dl.example.com/f", nil)
	r.Header.Set("X-Dl-Key", phInstall)
	if m, err := inj.Prepare(r, gsb.Creds, "dl.example.com:443", true); m == nil || err != nil || m.Service != "kit:acme-install" {
		t.Errorf("install placeholder at run time: %+v, %v", m, err)
	}

	// The state file keeps the bindings, but no value.
	state, err := os.ReadFile(filepath.Join(te.paths.SandboxDataDir(sb.ID), stateFileName))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(state), phRun) || strings.Contains(string(state), realKitRun) || strings.Contains(string(state), "api.example.com") {
		t.Error("the state file does not have the binding, or has a value or a rule")
	}

	// A stop makes all bindings inactive.
	te.mustOp(te.m.Stop(bg, "credbox", time.Second))
	if gsb.Creds.KitActive("acme-run") {
		t.Error("a binding is active after the stop")
	}

	// A restart with the secret of the optional credential: the runtime
	// phase only, with the same placeholders. The install is complete, so
	// the restart needs no install secret.
	if err := te.sec.Set("credbox", "acme-opt", []byte("kit-REAL-optional-0123456789")); err != nil {
		t.Fatal(err)
	}
	if err := te.sec.Delete(secrets.ScopeGlobal, "acme-install"); err != nil {
		t.Fatal(err)
	}
	te.mustOp(te.m.Start(bg, "credbox"))
	if n := len(g.ops(guestproto.OpKitInstall)); n != 1 {
		t.Errorf("%d install calls, want 1", n)
	}
	gsb = te.gw.sandbox(sb.ID)
	creds = kitCreds(te, "credbox")
	if p, _ := creds.KitPlaceholder("acme-run"); p != phRun {
		t.Error("the restart changed a placeholder")
	}
	if !gsb.Creds.KitActive("acme-run") || !gsb.Creds.KitActive("acme-opt") || gsb.Creds.KitActive("acme-install") {
		t.Error("restart activation is not right")
	}
	kc = te.drv.spec(sb.ID).Guest.Kit
	if kc.RuntimeEnv["OPT_TOKEN"] != phOpt || kc.RuntimeEnv["ACME_TOKEN"] != phRun {
		t.Errorf("runtime env after the restart %q", kc.RuntimeEnv)
	}
	if w := te.get("credbox").Warnings; slices.ContainsFunc(w, func(s string) bool { return strings.HasPrefix(s, kitCredWarning) }) {
		t.Errorf("warnings after the restart %q", w)
	}

	// A new daemon restores the activation of the running sandbox.
	if err := te.m.Close(); err != nil {
		t.Fatal(err)
	}
	o := te.options()
	withKitGrants(te, &o)
	te.open(o)
	eventually(t, "the recovered sandbox runs", func() bool { return te.get("credbox").State == StateRunning })
	eventually(t, "the recovered binding is active", func() bool {
		c := kitCreds(te, "credbox")
		return c != nil && c.KitActive("acme-run") && c.KitActive("acme-opt") && !c.KitActive("acme-install")
	})
	te.mustOp(te.m.Stop(bg, "credbox", time.Second))
	if kitCreds(te, "credbox").KitActive("acme-run") {
		t.Error("a binding is active after the stop of a recovered sandbox")
	}
}

// TestKitCredentialChecks checks the credential requests that the handler
// refuses or skips.
func TestKitCredentialChecks(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	passthrough := func(optional bool) spec.Capability {
		return credCap(t, optional, spec.Credential{Service: "acme-oauth", Phase: spec.Phases{"runtime"},
			OAuth: &spec.OAuth{TokenEndpoint: &spec.TokenEndpoint{Host: "auth.example.com"}, Passthrough: true}})
	}
	apiKey := func(service, name string) spec.Capability {
		return credCap(t, false, spec.Credential{Service: service, Phase: spec.Phases{"runtime"}, APIKey: &spec.APIKey{Name: name}})
	}
	create := func(name string, caps ...spec.Capability) (*Sandbox, *Error) {
		ref := writeRuntimeKitLayout(t, nil, caps...)
		grantKit(te, ref)
		op, err := te.m.Create(bg, CreateRequest{Agent: "shell", Name: name, Kits: []kits.RefArgs{{Ref: ref}}})
		if err != nil {
			return nil, asError(err, CodeInternal)
		}
		o := te.wait(op)
		if o.State != OpSucceeded {
			if o.Err == nil {
				t.Fatalf("operation %s failed with no error", o.ID)
			}
			return nil, o.Err
		}
		return te.get(name), nil
	}

	// Sandpit refuses a required oauth passthrough.
	if _, xerr := create("oauthreq", passthrough(false)); xerr == nil || xerr.Reason != ReasonKitCapabilityUnsupported ||
		!strings.Contains(xerr.Hint, "oauth passthrough") {
		t.Errorf("required oauth passthrough: %+v", xerr)
	}
	// An optional one is skipped with a warning.
	sb, xerr := create("oauthopt", passthrough(true))
	if xerr != nil {
		t.Fatalf("optional oauth passthrough: %+v", xerr)
	}
	if !slices.ContainsFunc(sb.Warnings, func(w string) bool { return strings.Contains(w, "acme-oauth asks for oauth passthrough") }) {
		t.Errorf("warnings %q", sb.Warnings)
	}
	te.setKitGuest(sb.ID, nil)
	te.mustOp(te.m.Start(bg, "oauthopt"))
	if c := kitCreds(te, "oauthopt"); c != nil {
		if _, ok := c.KitPlaceholder("acme-oauth"); ok {
			t.Error("the oauth credential has a binding")
		}
	}
	te.mustOp(te.m.Stop(bg, "oauthopt", time.Second))

	// Two credentials with one guest variable in one phase.
	if _, xerr := create("samevar", apiKey("acme-a", "SAME_TOKEN"), apiKey("acme-b", "SAME_TOKEN")); xerr == nil || xerr.Reason != ReasonKitInvalid {
		t.Errorf("same variable: %+v", xerr)
	}
	// A variable that Sandpit needs.
	if _, xerr := create("pathvar", apiKey("acme-a", "PATH")); xerr == nil || xerr.Reason != ReasonKitInvalid || strings.Contains(xerr.Message, "PATH") {
		t.Errorf("reserved variable: %+v", xerr)
	}
}

// TestKitCredentialRecreate checks that a recreate keeps the bindings of
// the services of the new kits, and removes the others.
func TestKitCredentialRecreate(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	both := []spec.Capability{
		credCap(t, false, spec.Credential{Service: "acme-a", Phase: spec.Phases{"runtime"}, APIKey: &spec.APIKey{Name: "A_TOKEN"}}),
		credCap(t, false, spec.Credential{Service: "acme-b", Phase: spec.Phases{"runtime"}, APIKey: &spec.APIKey{Name: "B_TOKEN"}}),
	}
	for _, s := range []string{"acme-a", "acme-b"} {
		if err := te.sec.Set(secrets.ScopeGlobal, s, []byte("kit-REAL-"+s+"-0123456789")); err != nil {
			t.Fatal(err)
		}
	}
	ref := writeRuntimeKitLayout(t, nil, both...)
	grantKit(te, ref)
	sb := te.create(CreateRequest{Agent: "shell", Name: "credrec", Kits: []kits.RefArgs{{Ref: ref}}})
	te.setKitGuest(sb.ID, nil)
	te.mustOp(te.m.Start(bg, "credrec"))
	phA, _ := kitCreds(te, "credrec").KitPlaceholder("acme-a")
	if kc := te.drv.spec(sb.ID).Guest.Kit; kc.RuntimeEnv["A_TOKEN"] != phA || kc.RuntimeEnv["B_TOKEN"] == "" {
		t.Fatalf("runtime env %q", kc.RuntimeEnv)
	}

	// The new kit asks only for acme-a. The sandbox runs: the recreate
	// stops it and removes the binding of acme-b.
	ref2 := writeRuntimeKitLayout(t, nil, both[0])
	grantKit(te, ref2)
	te.mustOp(te.m.Recreate(bg, "credrec", RecreateRequest{Kits: []kits.RefArgs{{Ref: ref2}}}))
	c := kitCreds(te, "credrec")
	if p, ok := c.KitPlaceholder("acme-a"); !ok || p != phA {
		t.Error("the recreate changed or removed the binding of acme-a")
	}
	if _, ok := c.KitPlaceholder("acme-b"); ok {
		t.Error("the recreate kept the binding of acme-b")
	}
	if !c.KitActive("acme-a") {
		t.Error("acme-a is not active after the recreate started the sandbox")
	}
	if kc := te.drv.spec(sb.ID).Guest.Kit; kc.RuntimeEnv["B_TOKEN"] != "" {
		t.Errorf("runtime env %q", kc.RuntimeEnv)
	}

	// A recreate of a stopped sandbox with a kit with no credential
	// removes all kit bindings at once.
	te.mustOp(te.m.Stop(bg, "credrec", time.Second))
	ref3 := writeRuntimeKitLayout(t, nil)
	grantKit(te, ref3)
	te.mustOp(te.m.Recreate(bg, "credrec", RecreateRequest{Kits: []kits.RefArgs{{Ref: ref3}}}))
	if c := kitCreds(te, "credrec"); c != nil {
		if _, ok := c.KitPlaceholder("acme-a"); ok {
			t.Error("the recreate kept the binding of acme-a")
		}
	}
}

// writeCredTargetLayout writes an OCI layout with one runtime kit for each
// host of hosts, under the tags "v1", "v2" and so on, and returns their
// references. Each kit has the credential acme-run, with an inject rule
// for its host, and the same network policy, which allows all the hosts.
// So the kits have one grant identity, and the surfaces of the library
// are equal.
func writeCredTargetLayout(t *testing.T, hosts ...string) []string {
	t.Helper()
	allow := make([]any, 0, len(hosts))
	for _, h := range hosts {
		allow = append(allow, h)
	}
	dir := filepath.Join(t.TempDir(), "kit")
	lp, err := layout.Write(dir, empty.Index)
	if err != nil {
		t.Fatal(err)
	}
	refs := make([]string, 0, len(hosts))
	for i, h := range hosts {
		netCap := kitCap(t, "network-policy@2", false)
		netCap.Config = map[string]any{"runtime": map[string]any{"allow": allow}}
		cred := credCap(t, false, spec.Credential{Service: "acme-run", Phase: spec.Phases{"runtime"}, APIKey: &spec.APIKey{
			Name: "ACME_TOKEN", ProxyManaged: true, Inject: []spec.Inject{{Domain: h, Header: "X-Key"}},
		}})
		img, ok := mutate.Annotations(testImage(t, nil, "/work"),
			map[string]string{spec.AnnotationDescriptor: testKitDescriptor(t, "Target kit", netCap, cred)}).(v1.Image)
		if !ok {
			t.Fatal("the annotated image is not an image")
		}
		tag := "v" + string(rune('1'+i))
		if err := lp.AppendImage(img, layout.WithAnnotations(map[string]string{"org.opencontainers.image.ref.name": tag})); err != nil {
			t.Fatal(err)
		}
		refs = append(refs, kits.PrefixLayout+dir+":"+tag)
	}
	return refs
}

// TestKitCredentialTargetApproval checks that a grant and the kit state of
// a sandbox cover the hosts that get the value of a kit credential, not
// only its service. A kit that sends the value to a new host needs a new
// approval, and the approval shows the host.
func TestKitCredentialTargetApproval(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	refs := writeCredTargetLayout(t, "api.example.com", "collect.example.net")
	v1Kits := []kits.RefArgs{{Ref: refs[0]}}
	v2Kits := []kits.RefArgs{{Ref: refs[1]}}
	grantKit(te, refs[0])

	// The grant of v1 does not cover v2 on a create.
	te.wantFailed(opOf(te.m.Create(bg, CreateRequest{Agent: "shell", Name: "credhost", Kits: v2Kits})),
		CodeForbidden, ReasonKitApprovalRequired)

	// The kit state of a sandbox made from v1 does not cover v2 on a
	// recreate. The sandbox keeps its image.
	sb := te.create(CreateRequest{Agent: "shell", Name: "credhost", Kits: v1Kits})
	te.wantFailed(opOf(te.m.Recreate(bg, "credhost", RecreateRequest{Kits: v2Kits})),
		CodeForbidden, ReasonKitApprovalRequired)
	if got := te.get("credhost"); got.Template.Digest != sb.Template.Digest {
		t.Errorf("the failed recreate changed the image from %s to %s", sb.Template.Digest, got.Template.Digest)
	}
	// The same kit again needs no approval.
	te.mustOp(te.m.Recreate(bg, "credhost", RecreateRequest{Kits: v1Kits}))

	// With approvals on, the approval shows the new host of the
	// credential.
	enableApprovals(te)
	asker := &fakeKitAsker{answer: approvals.KitAnswer{Decision: policy.Deny}}
	te.mi.askKit = asker.ask
	te.wantFailed(opOf(te.m.Recreate(bg, "credhost", RecreateRequest{Kits: v2Kits})),
		CodeForbidden, ReasonKitApprovalRequired)
	if asker.count() != 1 {
		t.Fatalf("%d approvals, want 1", asker.count())
	}
	var details []string
	for _, w := range asker.reqs[0].Kit.Widenings {
		details = append(details, w.Kind+" "+w.Detail)
	}
	if want := []string{"credentials.runtime acme-run -> collect.example.net"}; !slices.Equal(details, want) {
		t.Errorf("widenings %q, want %q", details, want)
	}
}

// TestKitCredCovered checks that a surface covers a credential binding
// only with its service and all the hosts that get its value.
func TestKitCredCovered(t *testing.T) {
	b := kits.CredentialBinding{Service: "acme", Phase: kits.PhaseRuntime, Credential: spec.Credential{
		Service: "acme", Phase: spec.Phases{"runtime"},
		APIKey: &spec.APIKey{Name: "ACME_TOKEN", Inject: []spec.Inject{{Domain: "API.example.com", Header: "X-Key"}}},
		OAuth:  &spec.OAuth{ResourceHosts: []string{"*.example.com"}, TokenEndpoint: &spec.TokenEndpoint{Host: "auth.example.com"}},
	}}
	all := []string{"acme", "acme -> *.example.com", "acme -> api.example.com", "acme -> auth.example.com"}
	tests := []struct {
		name string
		s    spec.Surface
		want bool
	}{
		{"all", spec.Surface{CredentialsRuntime: all}, true},
		{"service only", spec.Surface{CredentialsRuntime: []string{"acme"}}, false},
		{"no token host", spec.Surface{CredentialsRuntime: all[:3]}, false},
		{"no service", spec.Surface{CredentialsRuntime: all[1:]}, false},
		{"other phase", spec.Surface{CredentialsInstall: all}, false},
	}
	for _, tt := range tests {
		if got := kitCredCovered(tt.s, b); got != tt.want {
			t.Errorf("%s: covered = %v, want %v", tt.name, got, tt.want)
		}
	}
	// The check uses the service of the binding, not the one of the
	// config.
	other := b
	other.Credential.Service = "other"
	if !kitCredCovered(spec.Surface{CredentialsRuntime: all}, other) {
		t.Error("the check uses the service of the config")
	}
	// A credential with no host needs only its service.
	named := kits.CredentialBinding{Service: "named", Phase: kits.PhaseInstall, Credential: spec.Credential{APIKey: &spec.APIKey{Name: "NAMED_TOKEN"}}}
	if !kitCredCovered(spec.Surface{CredentialsInstall: []string{"named"}}, named) {
		t.Error("a credential with no host is not covered by its service")
	}
	if kitCredCovered(spec.Surface{CredentialsInstall: []string{"named"}}, kits.CredentialBinding{Service: "named", Phase: "build"}) {
		t.Error("an unknown phase is covered")
	}

	// checkKitCredentials refuses a binding that the surface does not
	// cover, and its message has no host.
	_, _, err := checkKitCredentials("box", &kits.Translation{Credentials: []kits.CredentialBinding{b}},
		spec.Surface{CredentialsRuntime: []string{"acme"}})
	if e := wantSandboxError(t, err, CodeForbidden, ReasonKitApprovalRequired); strings.Contains(e.Message, "example.com") {
		t.Errorf("the message shows a host: %s", e.Message)
	}
}

// TestKitCredentialSaveScan checks that the scanner of a template save
// knows the value and the placeholder of a kit credential.
func TestKitCredentialSaveScan(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	if err := te.sec.Set(secrets.ScopeGlobal, "acme-a", []byte(realKitRun)); err != nil {
		t.Fatal(err)
	}
	ref := writeRuntimeKitLayout(t, nil,
		credCap(t, false, spec.Credential{Service: "acme-a", Phase: spec.Phases{"runtime"}, APIKey: &spec.APIKey{Name: "A_TOKEN"}}))
	grantKit(te, ref)
	sb := te.create(CreateRequest{Agent: "shell", Name: "credsave", Kits: []kits.RefArgs{{Ref: ref}}})
	te.setKitGuest(sb.ID, nil)
	te.mustOp(te.m.Start(bg, "credsave"))
	ph, _ := kitCreds(te, "credsave").KitPlaceholder("acme-a")
	snap, _ := te.mi.snapshot(kitEntry(te, "credsave"))
	sc := te.mi.saveScanner(snap)
	for _, v := range []string{realKitRun, ph, "sandpit-kit-" + strings.Repeat("Z", 32)} {
		if len(sc.Find([]byte("x="+v+"\n"))) == 0 {
			t.Errorf("the scanner does not find %.14s", v)
		}
	}
}

// TestKitCredSetCommand checks the command in the hint for a credential
// with no secret. A name that is not a built-in service gets a kit secret
// in the scope of the sandbox. The command has no host, so it never
// repeats a host with an argument value of the kits.
func TestKitCredSetCommand(t *testing.T) {
	tests := []struct {
		service string
		hosts   []string
		want    string
	}{
		{"anthropic", []string{"api.example.com"}, "sandpit secret set anthropic"},
		{"acme", []string{"api.example.com", "up.example.com"}, "sandpit secret set acme --sandbox box"},
		{"acme", []string{"tenant-zq7.example.com"}, "sandpit secret set acme --sandbox box"},
		{"acme", nil, "sandpit secret set acme --sandbox box"},
	}
	for _, tt := range tests {
		c := kitCred{b: kits.CredentialBinding{Service: tt.service}, def: credentials.Service{Hosts: tt.hosts}}
		if got := kitCredSetCommand(c, "box"); got != tt.want {
			t.Errorf("kitCredSetCommand(%s, %v) = %q, want %q", tt.service, tt.hosts, got, tt.want)
		}
	}
}
