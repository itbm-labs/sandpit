package sandbox

import (
	"archive/tar"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/internal/templates/agentlayer"
	"github.com/itbm-labs/sandpit/internal/templates/agentversions"
	"github.com/itbm-labs/sandpit/internal/templates/agentversions/versionstest"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// importOfficial imports a test image with the tag ref into the template
// store, as the import of a build with sandpit template build does.
func importOfficial(t *testing.T, te *testEnv, ref string) {
	t.Helper()
	tag, err := name.NewTag(ref)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(realTempDir(t), "image.tar")
	img := testImage(t, map[string]string{templates.LabelAgentName: "kiro"}, "/home/agent/workspace")
	if err := tarball.WriteToFile(p, tag, img); err != nil {
		t.Fatal(err)
	}
	te.mustOp(te.m.PullTemplate(bg, "docker-archive:"+p))
}

// fakeLayers is a layerMaker that writes a layer with one file.
type fakeLayers struct {
	mu    sync.Mutex
	calls []*officialtemplates.Layer
	err   error
	// gate, when set, holds Write until it is closed or the context ends.
	gate chan struct{}
}

func (f *fakeLayers) Write(ctx context.Context, l *officialtemplates.Layer, w io.Writer, progress func(string)) error {
	f.mu.Lock()
	f.calls = append(f.calls, l)
	err, gate := f.err, f.gate
	f.mu.Unlock()
	progress("downloading " + l.Downloads[0].Name)
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if err != nil {
		return err
	}
	tw := tar.NewWriter(w)
	body := l.Downloads[0].Name
	if err := tw.WriteHeader(&tar.Header{Name: "usr/local/agent", Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg, Format: tar.FormatPAX}); err != nil {
		return err
	}
	if _, err := io.WriteString(tw, body); err != nil {
		return err
	}
	return tw.Close()
}

func (f *fakeLayers) setErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err = err
}

// hold makes the next Write calls wait for a call of the result.
func (f *fakeLayers) hold() (release func()) {
	gate := make(chan struct{})
	f.setGate(gate)
	return func() {
		f.setGate(nil)
		close(gate)
	}
}

func (f *fakeLayers) setGate(gate chan struct{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gate = gate
}

func (f *fakeLayers) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// officialEnv is a testEnv that can make the official templates: it has a
// registry with a base image, and a fakeLayers.
type officialEnv struct {
	*testEnv
	layers *fakeLayers
	// vendors has the versions of the agents.
	vendors *versionstest.Registry
	// base is the reference of the base image, and cur the name of the
	// Kiro template on it.
	base, cur string
	// down makes the registry refuse each request with this HTTP status.
	down atomic.Int64
}

func newOfficialEnv(t *testing.T, opts ...envOpt) *officialEnv {
	t.Helper()
	oe := &officialEnv{testEnv: newTestEnv(t, opts...), layers: &fakeLayers{}, vendors: versionstest.New(t)}
	oe.mi.layers = oe.layers
	oe.openVersions()
	oe.mi.setAgentVersion = func(agent, version string) error {
		oe.setAgent(agent, config.Agent{Version: version})
		return nil
	}
	h := registry.New(registry.Logger(log.New(io.Discard, "", 0)))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if st := oe.down.Load(); st != 0 {
			http.Error(w, "down", int(st))
			return
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	oe.base = strings.TrimPrefix(srv.URL, "http://") + "/sandpit/base:1"
	oe.push("base")
	oe.setSettings(func(s *config.Settings) { s.Templates.BaseImage = oe.base })
	var err error
	if oe.cur, err = officialtemplates.RefFor("kiro", oe.base); err != nil {
		t.Fatal(err)
	}
	return oe
}

// setAgent changes the settings of an agent. An operation can read the old
// map at the same time.
func (oe *officialEnv) setAgent(name string, a config.Agent) {
	oe.setSettings(func(s *config.Settings) {
		s.Agents = maps.Clone(s.Agents)
		s.Agents[name] = a
	})
}

// openVersions opens the record of the agent versions, as a start of the
// daemon does.
func (oe *officialEnv) openVersions() {
	oe.mi.versions = agentversions.Open(oe.paths.AgentVersionsFile(), agentversions.NewSource(agentlayer.New(oe.vendors)), oe.mi.log)
}

// push pushes a base image with the label version.
func (oe *officialEnv) push(version string) {
	oe.t.Helper()
	r, err := name.ParseReference(oe.base)
	if err != nil {
		oe.t.Fatal(err)
	}
	if err := remote.Write(r, testImage(oe.t, map[string]string{"version": version}, "/")); err != nil {
		oe.t.Fatal(err)
	}
}

// The daemon makes an official template at the first create that needs it.
func TestOfficialTemplateMade(t *testing.T) {
	oe := newOfficialEnv(t)
	ch, stop := oe.bus.Subscribe(events.Filter{Types: []string{events.TypeOperation}})
	defer stop()
	sb := oe.create(CreateRequest{Agent: "kiro", Mode: ModeMountless})
	if sb.Template.Ref != oe.cur || sb.Template.Digest == "" {
		t.Fatalf("template %+v, want %s", sb.Template, oe.cur)
	}
	tm, err := oe.tpl.Get(oe.cur)
	if err != nil {
		t.Fatal(err)
	}
	// The config comes from the Dockerfile of the template, and the other
	// values from the base image.
	c := tm.Config
	if c.User != "agent" || c.Workdir != "/home/agent/workspace" || c.Labels[templates.LabelAgentName] != "kiro" ||
		c.Labels["version"] != "base" || !slices.Contains(c.Env, "IMAGE_VAR=1") {
		t.Errorf("config %+v", c)
	}
	if a := oe.layers.calls[0].Downloads[0]; !strings.HasPrefix(a.Name, "Kiro CLI") {
		t.Errorf("the layer has %s", a.Name)
	}
	// The progress lines come through the operation of the create.
	var lines []string
	for len(ch) > 0 {
		e := <-ch
		if op, ok := e.Data.(*Operation); ok && op.Progress != "" {
			lines = append(lines, op.Progress)
		}
	}
	all := strings.Join(lines, "\n")
	for _, want := range []string{"making the template " + oe.cur, "looking for the base image " + oe.base, "downloading Kiro CLI", "made " + oe.cur} {
		if !strings.Contains(all, want) {
			t.Errorf("no progress line %q in:\n%s", want, all)
		}
	}

	// The next create and an explicit reference use the template of the
	// store, with no network.
	oe.down.Store(http.StatusServiceUnavailable)
	sb = oe.create(CreateRequest{Agent: "kiro", Mode: ModeMountless, Name: "kiro-explicit", Template: oe.cur})
	if sb.Template.Ref != oe.cur || oe.layers.count() != 1 {
		t.Fatalf("template %+v, %d layers made", sb.Template, oe.layers.count())
	}
	// Another agent on the same base needs only its own layer.
	sb = oe.create(CreateRequest{Agent: "opencode", Mode: ModeMountless})
	if oe.layers.count() != 2 || !strings.HasPrefix(sb.Template.Ref, officialtemplates.Registry+"/opencode:") {
		t.Fatalf("template %+v, %d layers made", sb.Template, oe.layers.count())
	}
}

// A pull of the name makes the template, and looks for a new base image
// each time.
func TestOfficialTemplatePull(t *testing.T) {
	oe := newOfficialEnv(t)
	pull := func() *Operation {
		t.Helper()
		return oe.mustOp(oe.m.PullTemplate(bg, oe.cur))
	}
	first := pull().Template
	if first == nil || !slices.Contains(first.Refs, oe.cur) {
		t.Fatalf("template %+v", first)
	}
	if again := pull().Template; again.Digest != first.Digest || oe.layers.count() != 1 {
		t.Errorf("the second pull gave %s, want %s; %d layers made", again.Digest, first.Digest, oe.layers.count())
	}
	// A new base image gives a new template with the same layer.
	oe.push("new base")
	next := pull().Template
	if next.Digest == first.Digest || next.Config.Labels["version"] != "new base" || oe.layers.count() != 1 {
		t.Errorf("a new base image gave %s with the labels %v; %d layers made", next.Digest, next.Config.Labels, oe.layers.count())
	}
}

// Only the names of this Sandpit version and of the base image of the
// settings can be made. The daemon never pulls such a name.
func TestOfficialTemplateStale(t *testing.T) {
	oe := newOfficialEnv(t)
	old := "sandpit.invalid/kiro:0123456789ab"
	_, err := oe.m.Create(bg, CreateRequest{Agent: "kiro", Mode: ModeMountless, Template: old})
	e := wantCode(t, err, CodeNotFound)
	if !strings.Contains(e.Message, old+" is not on this host") || !strings.Contains(e.Message, "is not the one of this Sandpit version and base image") ||
		!strings.Contains(e.Hint, "--official kiro") {
		t.Errorf("error %q, hint %q", e.Message, e.Hint)
	}
	if total, _ := oe.m.Counts(); total != 0 {
		t.Fatalf("%d sandboxes", total)
	}
	o, err := oe.m.PullTemplate(bg, old)
	if err != nil {
		t.Fatal(err)
	}
	if o = oe.wait(o); o.State != OpFailed || o.Err == nil || o.Err.Code != CodeNotFound || !strings.Contains(o.Err.Hint, "--official kiro") {
		t.Fatalf("pull op %+v, error %+v", o, o.Err)
	}
	// The name follows templates.base_image.
	oe.setSettings(func(s *config.Settings) { s.Templates.BaseImage = "registry.example.com/sandpit/base:7" })
	_, err = oe.m.Create(bg, CreateRequest{Agent: "kiro", Mode: ModeMountless, Template: oe.cur})
	wantCode(t, err, CodeNotFound)
	if n := oe.layers.count(); n != 0 {
		t.Errorf("%d layers made", n)
	}
	for _, ref := range []string{"ghcr.io/itbm-labs/sandpit/base:1", "oci-layout:/x:y", "docker-archive:/x.tar", "sandpit.invalid/nope:1", "ghcr.io/itbm-labs/sandpit/kiro:1"} {
		if e := oe.mi.checkOfficial(ref); e != nil {
			t.Errorf("%s: %v", ref, e)
		}
	}
}

// A template that the CLI built from the Dockerfile and imported works as
// one that the daemon made.
func TestOfficialTemplateImported(t *testing.T) {
	oe := newOfficialEnv(t)
	importOfficial(t, oe.testEnv, oe.cur)
	sb := oe.create(CreateRequest{Agent: "kiro", Mode: ModeMountless})
	if sb.Template.Ref != oe.cur || oe.layers.count() != 0 {
		t.Fatalf("template %+v, %d layers made", sb.Template, oe.layers.count())
	}
}

// Each failure tells the user what happened and what to do next.
func TestOfficialTemplateErrors(t *testing.T) {
	oe := newOfficialEnv(t)
	const pin = "Kiro CLI 1.0"
	for name, tc := range map[string]struct {
		err       error
		down      int
		code      string
		msg, hint string
	}{
		"network":        {err: &agentlayer.Error{Reason: agentlayer.ReasonNetwork, Name: pin, Host: "vendor.example.com", Err: errors.New("no route")}, code: CodeUnavailable, msg: "no route", hint: "connect to vendor.example.com. Behind a proxy, set HTTPS_PROXY"},
		"certificate":    {err: &agentlayer.Error{Reason: agentlayer.ReasonNetwork, Name: pin, Host: "vendor.example.com", Err: &tls.CertificateVerificationError{Err: x509.UnknownAuthorityError{}}}, code: CodeUnavailable, msg: "certificate", hint: "does not trust the certificate of vendor.example.com. When a proxy"},
		"gone":           {err: &agentlayer.Error{Reason: agentlayer.ReasonStatus, Name: pin, Host: "vendor.example.com", Status: 404}, code: CodeUnavailable, msg: "HTTP status 404", hint: "Upgrade Sandpit"},
		"server error":   {err: &agentlayer.Error{Reason: agentlayer.ReasonStatus, Name: pin, Host: "vendor.example.com", Status: 502}, code: CodeUnavailable, msg: "HTTP status 502", hint: "try again: sandpit template build --official kiro"},
		"redirect":       {err: &agentlayer.Error{Reason: agentlayer.ReasonRedirect, Name: pin, Host: "vendor.example.com", Err: errors.New("sent to \x1b[2Jevil")}, code: CodeUnavailable, msg: "sent to ", hint: "Upgrade Sandpit"},
		"checksum":       {err: &agentlayer.Error{Reason: agentlayer.ReasonChecksum, Name: pin, Host: "vendor.example.com", Err: errors.New("sha256 aa")}, code: CodeUnavailable, msg: "does not have the pinned checksum", hint: "another network"},
		"content":        {err: &agentlayer.Error{Reason: agentlayer.ReasonContent, Name: pin, Host: "vendor.example.com", Err: errors.New("no LICENSE")}, code: CodeUnavailable, msg: "is not valid", hint: "Tell the Sandpit project"},
		"disk full":      {err: fmt.Errorf("write layer: %w", syscall.ENOSPC), code: CodeUnavailable, msg: "not enough free disk space to make the official template kiro", hint: "Free some disk space"},
		"no base image":  {down: http.StatusNotFound, code: CodeNotFound, msg: "the base image", hint: "Check the setting templates.base_image"},
		"registry login": {down: http.StatusForbidden, code: CodeForbidden, msg: "the base image", hint: "log in to the registry on the daemon host"},
		"registry down":  {down: http.StatusBadGateway, code: CodeUnavailable, msg: "the base image", hint: "connect to the registry of the base image " + oe.base},
	} {
		t.Run(name, func(t *testing.T) {
			oe.layers.setErr(tc.err)
			oe.down.Store(int64(tc.down))
			o, err := oe.m.PullTemplate(bg, oe.cur)
			if err != nil {
				t.Fatal(err)
			}
			if o = oe.wait(o); o.State != OpFailed || o.Err == nil {
				t.Fatalf("operation %+v", o)
			}
			if o.Err.Code != tc.code || !strings.Contains(o.Err.Message, "make the official template kiro: ") ||
				!strings.Contains(o.Err.Message, tc.msg) || !strings.Contains(o.Err.Hint, tc.hint) || strings.Contains(o.Err.Message, "\x1b") {
				t.Errorf("code %s\nerror %q\nhint %q", o.Err.Code, o.Err.Message, o.Err.Hint)
			}
		})
	}
	oe.layers.setErr(nil)
	oe.down.Store(0)
	oe.create(CreateRequest{Agent: "kiro", Mode: ModeMountless})
}

// An official template that the daemon cannot make does not stop the reuse
// of an existing sandbox: after an upgrade, the sandbox keeps its template.
func TestOfficialTemplateReuse(t *testing.T) {
	te := newTestEnv(t)
	cur, err := officialtemplates.RefFor("kiro", officialtemplates.DefaultBaseImage())
	if err != nil {
		t.Fatal(err)
	}
	importOfficial(t, te, cur)
	first := te.create(CreateRequest{Agent: "kiro", Mode: ModeMountless, Name: "kiro-keep"})
	// Another base image gives another official name, which the store does
	// not have. An old name in the settings is one that the daemon cannot
	// make.
	const old = "sandpit.invalid/kiro:0123456789ab"
	te.setSettings(func(s *config.Settings) {
		s.Templates.BaseImage = "registry.example.com/sandpit/base:7"
		s.Agents["kiro"] = config.Agent{Template: old}
	})
	again := te.create(CreateRequest{Agent: "kiro", Mode: ModeMountless, Name: "kiro-keep"})
	if again.ID != first.ID || again.Template.Ref != cur {
		t.Fatalf("reuse gave %s with %+v, want %s with %s", again.ID, again.Template, first.ID, cur)
	}
	if total, _ := te.m.Counts(); total != 1 {
		t.Fatalf("%d sandboxes", total)
	}
	// A new sandbox needs the template of the settings.
	_, err = te.m.Create(bg, CreateRequest{Agent: "kiro", Mode: ModeMountless, Name: "kiro-new"})
	wantCode(t, err, CodeNotFound)
}

// A create with a new worktree that needs an official template that the
// daemon cannot make fails before git makes the worktree and the branch. A
// worktree that exists keeps the reuse of its sandbox.
func TestOfficialTemplateWorktree(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	te := newTestEnv(t)
	repo := workspaceDir(t, "my-app")
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return string(out)
	}
	git("init", "-q", "-b", "main")
	git("-c", "user.name=T", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "first")
	wt := repo + ".worktrees/feature-k"
	const old = "sandpit.invalid/kiro:0123456789ab"
	te.setSettings(func(s *config.Settings) { s.Agents["kiro"] = config.Agent{Template: old} })

	_, err := te.m.Create(bg, CreateRequest{Agent: "kiro", Workspace: repo, Worktree: "feature-k"})
	wantCode(t, err, CodeNotFound)
	if _, err := os.Lstat(wt); !os.IsNotExist(err) {
		t.Errorf("the refused create made the worktree: %v", err)
	}
	if b := git("branch", "--list", "feature-k"); b != "" {
		t.Errorf("the refused create made the branch: %q", b)
	}
	// A bad branch name gives its own error.
	_, err = te.m.Create(bg, CreateRequest{Agent: "kiro", Workspace: repo, Worktree: "bad..name"})
	wantCode(t, err, CodeInvalid)

	cur, err := officialtemplates.RefFor("kiro", officialtemplates.DefaultBaseImage())
	if err != nil {
		t.Fatal(err)
	}
	importOfficial(t, te, cur)
	te.setSettings(func(s *config.Settings) { delete(s.Agents, "kiro") })
	first := te.create(CreateRequest{Agent: "kiro", Workspace: repo, Worktree: "feature-k"})
	if first.Workspace != wt {
		t.Fatalf("workspace %q", first.Workspace)
	}
	// With an old name in the settings, the worktree and its sandbox stay
	// usable.
	te.setSettings(func(s *config.Settings) { s.Agents["kiro"] = config.Agent{Template: old} })
	if o := te.mustOp(te.m.Create(bg, CreateRequest{Agent: "kiro", Workspace: repo, Worktree: "feature-k"})); o.Sandbox.ID != first.ID {
		t.Fatalf("no reuse for the worktree: %s, want %s", o.Sandbox.ID, first.ID)
	}
	// A new worktree needs the template of the settings.
	_, err = te.m.Create(bg, CreateRequest{Agent: "kiro", Workspace: repo, Worktree: "feature-n"})
	wantCode(t, err, CodeNotFound)
	if _, err := os.Lstat(repo + ".worktrees/feature-n"); !os.IsNotExist(err) {
		t.Errorf("the refused create made the worktree: %v", err)
	}
}
