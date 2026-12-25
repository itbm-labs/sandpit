package server

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	"github.com/google/go-containerregistry/pkg/v1/types"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/helperproto"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// These tests run the API with a real sandbox.Manager. Only the backend is
// a fake: pipeDriver serves a helper session and a guest agent over
// net.Pipe.

// pipeDriver is an in-memory backend.Driver.
type pipeDriver struct {
	mu    sync.Mutex
	boxes map[string]*pipeBox
}

type pipeBox struct {
	running  bool
	started  time.Time
	guest    *pipeGuest
	conns    []net.Conn
	sessions []*helperproto.Session
}

func newPipeDriver() *pipeDriver { return &pipeDriver{boxes: map[string]*pipeBox{}} }

func (d *pipeDriver) Name() string { return "gvisor" }

func (d *pipeDriver) Check(context.Context) backend.Check {
	return backend.Check{Name: "gvisor", Available: true}
}

func (d *pipeDriver) boxLocked(id string) *pipeBox {
	b := d.boxes[id]
	if b == nil {
		b = &pipeBox{guest: newPipeGuest()}
		d.boxes[id] = b
	}
	return b
}

func (d *pipeDriver) Prepare(_ context.Context, spec *backend.Spec) error {
	for _, s := range spec.Shadows {
		if err := os.MkdirAll(s.HostDir, 0o755); err != nil {
			return err
		}
	}
	return os.MkdirAll(spec.DataDir, 0o700)
}

func (d *pipeDriver) Start(_ context.Context, spec *backend.Spec) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	b := d.boxLocked(spec.ID)
	if b.running {
		return fmt.Errorf("sandbox %s already runs", spec.ID)
	}
	b.running, b.started = true, time.Now()
	return nil
}

func (d *pipeDriver) Stop(_ context.Context, id string, _ time.Duration) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	b := d.boxes[id]
	if b == nil {
		return nil
	}
	b.running = false
	for _, s := range b.sessions {
		s.Close()
	}
	for _, c := range b.conns {
		c.Close()
	}
	b.sessions, b.conns = nil, nil
	return nil
}

func (d *pipeDriver) Remove(_ context.Context, id string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if b := d.boxes[id]; b != nil && b.running {
		return errors.New("the sandbox still runs")
	}
	delete(d.boxes, id)
	return nil
}

func (d *pipeDriver) Status(_ context.Context, id string) (backend.Status, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	b := d.boxes[id]
	if b == nil || !b.running {
		return backend.Status{State: backend.StateStopped}, nil
	}
	return backend.Status{State: backend.StateRunning, HelperPID: 4242, StartedAt: b.started}, nil
}

func (d *pipeDriver) DialHelper(_ context.Context, id string) (net.Conn, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	b := d.boxes[id]
	if b == nil || !b.running {
		return nil, backend.ErrNotRunning
	}
	c1, c2 := net.Pipe()
	b.conns = append(b.conns, c2)
	go func() {
		sess, err := helperproto.Server(c2, helperproto.Hello{SandboxID: id, HelperPID: 4242})
		if err != nil {
			c2.Close()
			return
		}
		d.mu.Lock()
		b.sessions = append(b.sessions, sess)
		d.mu.Unlock()
		serveHelperControl(sess)
	}()
	return c1, nil
}

// pipeHelperMemory is the memory that the fake helper of pipeDriver
// reports.
const pipeHelperMemory = 96 << 20

// serveHelperControl answers the control requests of the daemon on a fake
// helper session, as the real helper does, until the session ends. OpStats
// gives pipeHelperMemory.
func serveHelperControl(sess *helperproto.Session) {
	for {
		hdr, st, err := sess.Accept()
		if err != nil {
			return
		}
		go func() {
			defer st.Close()
			var req helperproto.ControlRequest
			if hdr.Type != helperproto.TypeControl || helperproto.ReadJSON(st, &req) != nil {
				return
			}
			resp := helperproto.ControlResponse{OK: true}
			if req.Op == helperproto.OpStats {
				resp.MemoryBytes, resp.MemorySource = pipeHelperMemory, helperproto.MemorySourcePSS
			}
			_ = helperproto.WriteJSON(st, resp)
		}()
	}
}

func (d *pipeDriver) DialGuest(_ context.Context, id string) (net.Conn, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	b := d.boxes[id]
	if b == nil || !b.running {
		return nil, backend.ErrNotRunning
	}
	c1, c2 := net.Pipe()
	b.conns = append(b.conns, c2)
	g := b.guest
	go func() {
		_ = guestproto.Serve(c2, g)
		c2.Close()
	}()
	return c1, nil
}

func (d *pipeDriver) DiskUsage(context.Context, string) (int64, error) { return 4096, nil }

func (d *pipeDriver) UnpackLayers(_ context.Context, _ []string, dst string) error {
	return os.MkdirAll(filepath.Join(dst, "etc"), 0o755)
}

func (d *pipeDriver) guest(id string) *pipeGuest {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.boxLocked(id).guest
}

// pipeGuest is a fake guest agent. An attached command sends a greeting,
// echoes stdin as stdout and exits with code 3 at close-stdin.
type pipeGuest struct {
	mu     sync.Mutex
	execs  map[string]guestproto.Request
	exited map[string]int
	puts   []string
	envs   []map[string]string
}

func newPipeGuest() *pipeGuest {
	return &pipeGuest{execs: map[string]guestproto.Request{}, exited: map[string]int{}}
}

func (g *pipeGuest) Serve(req guestproto.Request, st net.Conn) {
	defer st.Close()
	ok := guestproto.Response{OK: true}
	fail := func(f string, a ...any) {
		_ = guestproto.WriteJSON(st, guestproto.Response{Error: fmt.Sprintf(f, a...)})
	}
	switch req.Op {
	case guestproto.OpHello, guestproto.OpHealth:
		_ = guestproto.WriteJSON(st, guestproto.Response{OK: true, Version: guestproto.Version, Agent: "fake"})
	case guestproto.OpExecStart:
		g.mu.Lock()
		g.execs[req.ExecID] = req
		g.envs = append(g.envs, req.Env)
		delete(g.exited, req.ExecID)
		g.mu.Unlock()
		_ = guestproto.WriteJSON(st, guestproto.Response{OK: true, Running: true, PID: 100})
	case guestproto.OpExecStatus:
		g.mu.Lock()
		_, found := g.execs[req.ExecID]
		code, exited := g.exited[req.ExecID]
		g.mu.Unlock()
		switch {
		case !found && req.ExecID == guestproto.AgentExecID:
			_ = guestproto.WriteJSON(st, ok)
		case !found:
			fail("no exec %s", req.ExecID)
		case exited:
			_ = guestproto.WriteJSON(st, guestproto.Response{OK: true, ExitCode: &code})
		default:
			_ = guestproto.WriteJSON(st, guestproto.Response{OK: true, Running: true, PID: 100})
		}
	case guestproto.OpExecAttach:
		g.mu.Lock()
		_, found := g.execs[req.ExecID]
		g.mu.Unlock()
		if !found {
			fail("no exec %s", req.ExecID)
			return
		}
		_ = guestproto.WriteJSON(st, guestproto.Response{OK: true, Running: true})
		_ = guestproto.WriteTyped(st, guestproto.FrameStdout, []byte("hello from "+req.ExecID))
		for {
			typ, data, err := guestproto.ReadTyped(st)
			if err != nil {
				return
			}
			switch typ {
			case guestproto.FrameStdin:
				_ = guestproto.WriteTyped(st, guestproto.FrameStdout, data)
			case guestproto.FrameCloseStdin:
				g.mu.Lock()
				g.exited[req.ExecID] = 3
				g.mu.Unlock()
				b, _ := json.Marshal(guestproto.Exit{ExitCode: 3})
				_ = guestproto.WriteTyped(st, guestproto.FrameExit, b)
				return
			}
		}
	case guestproto.OpFilesGet:
		if req.Path == "/missing" {
			fail("%s: no such file or folder", req.Path)
			return
		}
		_ = guestproto.WriteJSON(st, ok)
		tw := tar.NewWriter(st)
		body := []byte("data of " + req.Path)
		_ = tw.WriteHeader(&tar.Header{Name: filepath.Base(req.Path), Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg})
		_, _ = tw.Write(body)
		_ = tw.Close()
	case guestproto.OpFilesPut:
		_ = guestproto.WriteJSON(st, ok)
		tr := tar.NewReader(st)
		var names []string
		for {
			h, err := tr.Next()
			if err != nil {
				break
			}
			names = append(names, h.Name)
		}
		_, _ = io.Copy(io.Discard, st)
		g.mu.Lock()
		g.puts = append(g.puts, names...)
		g.mu.Unlock()
		for _, n := range names {
			if n == "bad" {
				fail("cannot extract bad\x1b[2J")
				return
			}
		}
		_ = guestproto.WriteJSON(st, ok)
	case guestproto.OpShutdown:
		_ = guestproto.WriteJSON(st, ok)
	default:
		fail("unknown operation %q", req.Op)
	}
}

// pipeImage makes an OCI image with one small layer.
func pipeImage(t *testing.T, labels map[string]string) v1.Image {
	t.Helper()
	img := mutate.MediaType(empty.Image, types.OCIManifestSchema1)
	img = mutate.ConfigMediaType(img, types.OCIConfigJSON)
	cfg, err := img.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}
	cfg = cfg.DeepCopy()
	cfg.OS = "linux"
	cfg.Architecture = runtime.GOARCH
	cfg.Config.Env = []string{"PATH=/usr/bin:/bin"}
	cfg.Config.Labels = labels
	img, err = mutate.ConfigFile(img, cfg)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	body := []byte("hello")
	_ = tw.WriteHeader(&tar.Header{Name: "etc/hello", Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg})
	_, _ = tw.Write(body)
	_ = tw.Close()
	data := buf.Bytes()
	l, err := tarball.LayerFromOpener(func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data)), nil })
	if err != nil {
		t.Fatal(err)
	}
	img, err = mutate.AppendLayers(img, l)
	if err != nil {
		t.Fatal(err)
	}
	return img
}

// pipeLayout writes an OCI layout with the image "claude" and returns its
// folder.
func pipeLayout(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "layout")
	lp, err := layout.Write(dir, empty.Index)
	if err != nil {
		t.Fatal(err)
	}
	img := pipeImage(t, map[string]string{
		templates.LabelAgentName:  "claude",
		templates.LabelAgentRules: `["api.anthropic.com:443"]`,
	})
	if err := lp.AppendImage(img, layout.WithAnnotations(map[string]string{"org.opencontainers.image.ref.name": "claude"})); err != nil {
		t.Fatal(err)
	}
	return dir
}

// realEnv is a harness whose server has a real sandbox.Manager.
type realEnv struct {
	*harness
	mgr *sandbox.Manager
	drv *pipeDriver
}

func newRealEnv(t *testing.T) *realEnv {
	t.Helper()
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	lay := pipeLayout(t)
	env := &realEnv{drv: newPipeDriver()}
	h := newHarness(t, func(o *Options) {
		tpl, err := templates.Open(o.Paths.TemplatesDir(), env.drv)
		if err != nil {
			t.Fatal(err)
		}
		live := o.Settings
		m, err := sandbox.NewManager(context.Background(), sandbox.Options{
			Paths: o.Paths,
			Settings: func() config.Settings {
				s := live.Get()
				s.Agents = map[string]config.Agent{"claude": {Template: "oci-layout:" + lay + ":claude"}}
				s.Resources = config.Resources{CPUs: 1, Memory: 512 << 20, Disk: 1 << 30}
				return s
			},
			Drivers:   map[string]backend.Driver{"gvisor": env.drv},
			Templates: tpl,
			Policy:    o.Policy,
			Secrets:   o.Secrets,
			Bus:       o.Bus,
			CACertPEM: []byte("-----BEGIN CERTIFICATE-----\nfake\n-----END CERTIFICATE-----\n"),
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { m.Close() })
		env.mgr = m
		o.Manager = m
		o.Drivers = map[string]backend.Driver{"gvisor": env.drv}
	})
	env.harness = h
	return env
}

// waitOp polls an operation until it ends and checks that it succeeded.
func (e *realEnv) waitOp(op api.Operation) api.Operation {
	e.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		var o api.Operation
		e.expect(http.StatusOK, http.MethodGet, "/v1/operations/"+op.Id, nil, &o)
		switch o.State {
		case api.OperationStateSucceeded:
			return o
		case api.OperationStateFailed:
			e.t.Fatalf("operation %s %s failed: %+v", o.Kind, o.Id, o.Error)
		}
		time.Sleep(5 * time.Millisecond)
	}
	e.t.Fatalf("operation %s did not end", op.Id)
	return api.Operation{}
}

func TestRealManagerFlow(t *testing.T) {
	e := newRealEnv(t)
	const secret = "sk-ant-real-manager-secret"
	e.expect(http.StatusOK, http.MethodPut, "/v1/secrets/global/anthropic", map[string]string{"value": secret}, nil)

	// Create and start.
	var op api.Operation
	resp := e.expect(http.StatusAccepted, http.MethodPost, "/v1/sandboxes", map[string]any{"agent": "claude"}, &op,
		"Idempotency-Key", "real-create-1")
	if resp.Header.Get("Location") != "/v1/operations/"+op.Id {
		t.Errorf("Location %q", resp.Header.Get("Location"))
	}
	op = e.waitOp(op)
	if op.Sandbox == nil || op.Sandbox.Id == "" {
		t.Fatalf("operation %+v has no sandbox", op)
	}
	id, name := op.Sandbox.Id, op.Sandbox.Name

	// The same key gives the same operation and no second sandbox.
	var again api.Operation
	resp = e.expect(http.StatusAccepted, http.MethodPost, "/v1/sandboxes", map[string]any{"agent": "claude"}, &again,
		"Idempotency-Key", "real-create-1")
	if again.Id != op.Id || resp.Header.Get("Idempotent-Replayed") != "true" {
		t.Errorf("replay %s (%q), want %s", again.Id, resp.Header.Get("Idempotent-Replayed"), op.Id)
	}

	var sb api.Sandbox
	e.expect(http.StatusOK, http.MethodGet, "/v1/sandboxes/"+name, nil, &sb)
	if sb.Id != id || sb.State != api.SandboxStateRunning || sb.Backend != "gvisor" || sb.StartedAt == nil {
		t.Fatalf("sandbox %+v", sb)
	}
	if sb.Services == nil || len(*sb.Services) != 1 || (*sb.Services)[0] != "anthropic" {
		t.Errorf("services %v", sb.Services)
	}
	var list []api.Sandbox
	e.expect(http.StatusOK, http.MethodGet, "/v1/sandboxes?agent=claude", nil, &list)
	if len(list) != 1 || list[0].Id != id {
		t.Fatalf("list %+v", list)
	}
	e.expectError(http.StatusNotFound, "not_found", http.MethodGet, "/v1/sandboxes/nope", nil)

	// The credential placeholders stay in the daemon.
	full, err := e.mgr.Get(context.Background(), id)
	if err != nil || full.Creds == nil || len(full.Creds.Bindings) == 0 {
		t.Fatalf("manager sandbox creds %+v, %v", full, err)
	}

	// Template rules and the policy check with the sandbox credentials.
	var rules []api.PolicyRule
	e.expect(http.StatusOK, http.MethodGet, "/v1/policy/rules?sandbox="+name, nil, &rules)
	found := false
	for _, r := range rules {
		if r.Source == api.PolicyRuleSourceTemplate && r.Sandbox != nil && *r.Sandbox == name {
			found = true
		}
	}
	if !found {
		t.Errorf("no template rule for %s in %+v", name, rules)
	}
	var res api.PolicyCheckResult
	e.expect(http.StatusOK, http.MethodPost, "/v1/policy/check",
		map[string]string{"sandbox": id, "url": "https://api.anthropic.com/v1/messages"}, &res)
	if res.Decision != api.PolicyCheckResultDecisionAllow || !res.Intercept {
		t.Errorf("check %+v", res)
	}

	// A sandbox scope for a secret, by ID or by name.
	var sec api.Secret
	e.expect(http.StatusOK, http.MethodPut, "/v1/secrets/"+id+"/anthropic", map[string]string{"value": secret + "-box"}, &sec)
	if sec.Scope != name {
		t.Errorf("secret scope %q, want %q", sec.Scope, name)
	}
	e.expect(http.StatusNoContent, http.MethodDelete, "/v1/secrets/"+name+"/anthropic", nil, nil)

	// A command session that starts at its first attach.
	var x api.Exec
	e.expect(http.StatusCreated, http.MethodPost, "/v1/sandboxes/"+id+"/exec",
		map[string]any{"cmd": []string{"bash"}, "stdin": true}, &x)
	if x.Running || x.SandboxId != id {
		t.Fatalf("exec %+v", x)
	}
	c, _, err := dialAttach(t, e.harness, x.Id, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	gid := x.Id[strings.IndexByte(x.Id, '.')+1:]
	if typ, data := wsRecv(t, c); typ != guestproto.FrameStdout || data != "hello from "+gid {
		t.Fatalf("got %d %q", typ, data)
	}
	wsSend(t, c, guestproto.FrameStdin, "ping")
	if typ, data := wsRecv(t, c); typ != guestproto.FrameStdout || data != "ping" {
		t.Fatalf("got %d %q", typ, data)
	}
	wsSend(t, c, guestproto.FrameCloseStdin, "")
	if typ, data := wsRecv(t, c); typ != guestproto.FrameExit || data != `{"exit_code":3}` {
		t.Fatalf("got %d %q, want the exit frame", typ, data)
	}
	c.CloseNow()
	e.expect(http.StatusOK, http.MethodGet, "/v1/execs/"+x.Id, nil, &x)
	if x.Running || x.ExitCode == nil || *x.ExitCode != 3 {
		t.Errorf("exec after exit %+v", x)
	}
	e.expectError(http.StatusNotFound, "not_found", http.MethodGet, "/v1/execs/"+id+".0123456789ab", nil)

	// A detached session starts at once.
	e.expect(http.StatusCreated, http.MethodPost, "/v1/sandboxes/"+name+"/exec",
		map[string]any{"cmd": []string{"make", "test"}, "detach": true, "env": map[string]string{"A": "b"}}, &x)
	if !x.Running {
		t.Errorf("detached exec %+v", x)
	}
	e.expectError(http.StatusBadRequest, "invalid_argument", http.MethodPost, "/v1/sandboxes/"+id+"/exec",
		map[string]any{"cmd": []string{"a"}, "workdir": "rel"})

	// Files.
	_, body := e.do(http.MethodGet, "/v1/sandboxes/"+id+"/files?path=/home/agent/report.txt", nil)
	tr := tar.NewReader(bytes.NewReader(body))
	if hdr, err := tr.Next(); err != nil || hdr.Name != "report.txt" {
		t.Fatalf("tar %v, %v", hdr, err)
	}
	if b, _ := io.ReadAll(tr); string(b) != "data of /home/agent/report.txt" {
		t.Errorf("file %q", b)
	}
	e.expectError(http.StatusNotFound, "not_found", http.MethodGet, "/v1/sandboxes/"+id+"/files?path=/missing", nil)
	e.expect(http.StatusNoContent, http.MethodPut, "/v1/sandboxes/"+id+"/files?path=/home/agent/workspace",
		makeTar(t, map[string]string{"a.txt": "a"}), nil, "Content-Type", "application/x-tar")
	er := e.expectError(http.StatusBadRequest, "invalid_argument", http.MethodPut, "/v1/sandboxes/"+id+"/files?path=/home/agent/workspace",
		makeTar(t, map[string]string{"bad": "x"}), "Content-Type", "application/x-tar")
	if strings.ContainsRune(er.Message, 0x1b) {
		t.Errorf("guest text is not cleaned: %q", er.Message)
	}
	g := e.drv.guest(id)
	g.mu.Lock()
	puts := strings.Join(g.puts, ",")
	g.mu.Unlock()
	if puts != "a.txt,bad" {
		t.Errorf("guest puts %q", puts)
	}

	// System views count the sandbox.
	var info api.SystemInfo
	e.expect(http.StatusOK, http.MethodGet, "/v1/system/info", nil, &info)
	if info.SandboxesTotal != 1 || info.SandboxesRunning != 1 {
		t.Errorf("info counts %d/%d", info.SandboxesRunning, info.SandboxesTotal)
	}
	features := []string{
		api.FeatureOfficialTemplates, api.FeatureAgentVersions, api.FeatureBaseTemplates,
		api.FeatureAgentRun, api.FeatureSensitiveFolders, api.FeatureAgentConfig,
		api.FeatureUpdateLabels, api.FeatureBaseImage, api.FeaturePersonal,
		api.FeaturePackageCaches,
	}
	if got := deref(info.Features); !slices.Equal(got, features) {
		t.Errorf("info features %v, want %v", got, features)
	}
	var df api.DiskUsage
	e.expect(http.StatusOK, http.MethodGet, "/v1/system/df", nil, &df)
	if len(df.Sandboxes) != 1 || df.Sandboxes[0].Id != id || df.Sandboxes[0].Name != name {
		t.Errorf("df %+v", df)
	}

	// The template is in use.
	var tmpls []api.Template
	e.expect(http.StatusOK, http.MethodGet, "/v1/templates", nil, &tmpls)
	if len(tmpls) != 1 || !tmpls[0].InUse || tmpls[0].Agent == nil || *tmpls[0].Agent != "claude" {
		t.Fatalf("templates %+v", tmpls)
	}
	e.expectError(http.StatusConflict, "conflict", http.MethodDelete, "/v1/templates/"+tmpls[0].Id, nil)

	// Stop.
	e.expect(http.StatusAccepted, http.MethodPost, "/v1/sandboxes/"+id+"/stop?timeout=1", nil, &op)
	e.waitOp(op)
	e.expect(http.StatusOK, http.MethodGet, "/v1/sandboxes/"+id, nil, &sb)
	if sb.State != api.SandboxStateStopped {
		t.Errorf("state after stop %s", sb.State)
	}
	e.expectError(http.StatusConflict, "conflict", http.MethodPost, "/v1/sandboxes/"+id+"/exec",
		map[string]any{"cmd": []string{"ls"}})
	e.expectError(http.StatusConflict, "conflict", http.MethodGet, "/v1/sandboxes/"+id+"/files?path=/etc/hosts", nil)

	// Start again, then remove with force.
	e.expect(http.StatusAccepted, http.MethodPost, "/v1/sandboxes/"+name+"/start", nil, &op)
	e.waitOp(op)
	e.expect(http.StatusAccepted, http.MethodDelete, "/v1/sandboxes/"+id+"?force=true", nil, &op)
	e.waitOp(op)
	e.expectError(http.StatusNotFound, "not_found", http.MethodGet, "/v1/sandboxes/"+id, nil)
	e.expect(http.StatusOK, http.MethodGet, "/v1/sandboxes", nil, &list)
	if len(list) != 0 {
		t.Errorf("list after remove %+v", list)
	}

	// The template is free now.
	e.expect(http.StatusNoContent, http.MethodDelete, "/v1/templates/"+tmpls[0].Id, nil, nil)

	// No secret value and no placeholder in any answer.
	all := e.allBodies()
	if bytes.Contains(all, []byte(secret)) || strings.Contains(e.logs.String(), secret) {
		t.Error("a secret value leaked")
	}
	for _, b := range full.Creds.Bindings {
		if bytes.Contains(all, []byte(b.Placeholder)) {
			t.Errorf("the placeholder of %s is in an answer", b.Service)
		}
	}
}

func TestRealManagerValidation(t *testing.T) {
	e := newRealEnv(t)
	// The manager checks the request and the server maps its codes.
	e.expectError(http.StatusBadRequest, "invalid_argument", http.MethodPost, "/v1/sandboxes", map[string]any{"agent": "nosuchagent"})
	e.expectError(http.StatusBadRequest, "invalid_argument", http.MethodPost, "/v1/sandboxes",
		map[string]any{"agent": "claude", "name": "Bad Name!"})
	e.expectError(http.StatusNotFound, "not_found", http.MethodPost, "/v1/sandboxes/nope/start", nil)
	e.expectError(http.StatusNotFound, "not_found", http.MethodGet, "/v1/operations/nope", nil)
	e.expectError(http.StatusBadRequest, "invalid_argument", http.MethodPost, "/v1/templates/pull", map[string]string{"ref": "oci-layout:rel"})
	// A secret for a sandbox that does not exist.
	e.expectError(http.StatusNotFound, "not_found", http.MethodPut, "/v1/secrets/nobox/anthropic", map[string]string{"value": "v"})
	// A stopped sandbox (start false) refuses commands.
	var op api.Operation
	e.expect(http.StatusAccepted, http.MethodPost, "/v1/sandboxes", map[string]any{"agent": "claude", "start": false}, &op)
	op = e.waitOp(op)
	if op.Sandbox == nil || op.Sandbox.State != api.SandboxStateStopped {
		t.Fatalf("operation %+v", op)
	}
	er := e.expectError(http.StatusConflict, "conflict", http.MethodPost, "/v1/sandboxes/"+op.Sandbox.Id+"/exec",
		map[string]any{"cmd": []string{"ls"}})
	if er.Hint == nil || !strings.Contains(*er.Hint, "sandpit start") {
		t.Errorf("hint %v", er.Hint)
	}
}
