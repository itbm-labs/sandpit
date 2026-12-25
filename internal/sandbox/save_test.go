package sandbox

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/overlay"
	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/internal/templates/savelayer"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// exportDriver is the fake driver with backend.ChangeExporter. Its export
// writes the entries of the layer, and does not leave out the excluded
// paths, so that the tests see that the filter drops them.
type exportDriver struct {
	*fakeDriver

	xmu     sync.Mutex
	entries []exportEntry
	skipped []string
	opts    []backend.ExportOptions
	// exportErr is the error of the export after the layer.
	exportErr error
	// block makes the export write the first entry, close started, and
	// wait for the end of its context.
	block   bool
	started chan struct{}
	// stopHook, if set, runs at the start of each Stop with its context.
	stopHook func(ctx context.Context)
}

var _ backend.ChangeExporter = (*exportDriver)(nil)

func (d *exportDriver) Stop(ctx context.Context, id string, timeout time.Duration) error {
	d.xmu.Lock()
	hook := d.stopHook
	d.xmu.Unlock()
	if hook != nil {
		hook(ctx)
	}
	return d.fakeDriver.Stop(ctx, id, timeout)
}

type exportEntry struct {
	name string
	typ  byte
	body string
	link string
}

func reg(name, body string) exportEntry { return exportEntry{name: name, typ: tar.TypeReg, body: body} }

// withExporter makes the driver of the manager an exportDriver.
func withExporter(xd **exportDriver) envOpt {
	return func(te *testEnv, o *Options) {
		d := &exportDriver{fakeDriver: te.drv, started: make(chan struct{})}
		*xd = d
		o.Drivers = map[string]backend.Driver{"gvisor": d}
	}
}

func (d *exportDriver) setLayer(entries ...exportEntry) {
	d.xmu.Lock()
	defer d.xmu.Unlock()
	d.entries = entries
}

func (d *exportDriver) lastOptions(t *testing.T) backend.ExportOptions {
	t.Helper()
	d.xmu.Lock()
	defer d.xmu.Unlock()
	if len(d.opts) == 0 {
		t.Fatal("no export")
	}
	return d.opts[len(d.opts)-1]
}

func (d *exportDriver) ExportChanges(ctx context.Context, id string, o backend.ExportOptions, w io.Writer) (backend.ExportStats, error) {
	if st, _ := d.Status(ctx, id); st.State == backend.StateRunning {
		return backend.ExportStats{}, fmt.Errorf("sandbox %s is running; stop it before the export", id)
	}
	d.xmu.Lock()
	d.opts = append(d.opts, o)
	entries, skipped := slices.Clone(d.entries), slices.Clone(d.skipped)
	block, xerr := d.block, d.exportErr
	d.xmu.Unlock()
	tw := tar.NewWriter(w)
	var st backend.ExportStats
	for i, e := range entries {
		hdr := &tar.Header{Name: e.name, Typeflag: e.typ, Mode: 0o644, Linkname: e.link, ModTime: time.Unix(1_700_000_000, 0)}
		switch e.typ {
		case tar.TypeReg:
			hdr.Size = int64(len(e.body))
		case tar.TypeDir:
			hdr.Mode = 0o755
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return st, err
		}
		if hdr.Size > 0 {
			if _, err := io.WriteString(tw, e.body); err != nil {
				return st, err
			}
		}
		st.Entries++
		if block && i == 0 {
			if err := tw.Flush(); err != nil {
				return st, err
			}
			close(d.started)
			<-ctx.Done()
			return st, ctx.Err()
		}
	}
	if err := tw.Close(); err != nil {
		return st, err
	}
	st.Skipped = skipped
	return st, xerr
}

// newSaveEnv returns a test environment whose driver can export, with
// enough free disk space.
func newSaveEnv(t *testing.T) (*testEnv, *exportDriver) {
	t.Helper()
	var xd *exportDriver
	te := newTestEnv(t, withExporter(&xd))
	te.mi.diskFree = func(string) (int64, error) { return 1 << 40, nil }
	return te, xd
}

// fullSandbox returns the sandbox with its credentials.
func fullSandbox(t *testing.T, te *testEnv, key string) *Sandbox {
	t.Helper()
	e, xerr := te.mi.lookup(key)
	if xerr != nil {
		t.Fatal(xerr)
	}
	sb, _ := te.mi.snapshot(e)
	return sb
}

// layerOf returns the entries of the last layer of a template, by name.
func layerOf(t *testing.T, te *testEnv, tpl *templates.Template) map[string]string {
	t.Helper()
	blobs := filepath.Join(te.paths.TemplatesDir(), "layout", "blobs")
	read := func(d string) []byte {
		alg, hex, _ := strings.Cut(d, ":")
		b, err := os.ReadFile(filepath.Join(blobs, alg, hex))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	var mf struct {
		Layers []struct {
			Digest string `json:"digest"`
		} `json:"layers"`
	}
	if err := json.Unmarshal(read(tpl.Digest), &mf); err != nil || len(mf.Layers) == 0 {
		t.Fatalf("manifest of %s: %v %+v", tpl.ID, err, mf)
	}
	zr, err := gzip.NewReader(bytes.NewReader(read(mf.Layers[len(mf.Layers)-1].Digest)))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(zr)
	out := map[string]string{}
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		out[strings.TrimSuffix(hdr.Name, "/")] = string(b)
	}
	return out
}

// tempBlobs returns the temporary blob files of the template store.
func tempBlobs(t *testing.T, te *testEnv) []string {
	t.Helper()
	var out []string
	_ = filepath.WalkDir(filepath.Join(te.paths.TemplatesDir(), "layout"), func(p string, d os.DirEntry, err error) error {
		if err == nil && strings.Contains(d.Name(), ".tmp") {
			out = append(out, p)
		}
		return nil
	})
	return out
}

func saveOp(t *testing.T, te *testEnv, req SaveRequest) *Operation {
	t.Helper()
	op, err := te.m.SaveTemplate(context.Background(), req)
	if err != nil {
		t.Fatalf("save: %v", err)
	}
	if op.Kind != OpTemplateSave {
		t.Fatalf("operation kind %s", op.Kind)
	}
	return te.wait(op)
}

// A save of a stopped sandbox: the filter leaves out the excluded paths,
// removes the files that sandpit-init writes, and the store records the
// template with the reference.
func TestSaveTemplate(t *testing.T) {
	te, xd := newSaveEnv(t)
	sb := te.create(CreateRequest{Agent: "claude", Name: "box", Mode: ModeMountless})
	xd.setLayer(
		exportEntry{name: "etc", typ: tar.TypeDir},
		reg("etc/new.conf", "hello"),
		reg("etc/ssl/certs/ca-certificates.crt", "base\n# BEGIN Sandpit CA (written by sandpit-init)\nCA\n# END Sandpit CA\n"),
		reg("home/agent/.gitconfig", "[user]\n\tname = Test User\n\temail = test@example.com\n[core]\n\teditor = vim\n"),
		reg("etc/docker/certs.d/_default/hosts.toml", "# written by sandpit-init\nserver = \"x\"\n"),
		reg("proc/1/status", "x"),
		reg("tmp/scratch", "x"),
		reg("run/sandpit/agent.sock", "x"),
		reg("etc/resolv.conf", "nameserver 1.1.1.1\n"),
		reg("home/agent/.bash_history", "ls\n"),
		reg("root/.zsh_history", "ls\n"),
		reg("home/agent/.ash_history", "ls\n"),
		reg("home/agent/.local/share/fish/fish_history", "- cmd: ls\n"),
		reg("home/agent/.claude/projects/p.json", "{}"),
		reg("home/agent/.claude/.credentials.json", "{}"),
		reg("home/agent/.claude/settings.json", "{}"),
		reg("home/agent/project/main.go", "package main"),
		reg("srv/keep.txt", "keep"),
		reg("srv/skip/a.txt", "skip"),
		exportEntry{name: "srv/null", typ: tar.TypeChar},
	)
	xd.skipped = []string{"/srv/app.sock"}

	end := saveOp(t, te, SaveRequest{Sandbox: "box", Ref: "my-template:1", Exclude: []string{"/srv/skip"}})
	if end.State != OpSucceeded {
		t.Fatalf("save failed: %+v", end.Err)
	}
	if end.Target != "docker.io/library/my-template:1" {
		t.Errorf("target %q", end.Target)
	}
	if end.Template == nil || !slices.Contains(end.Template.Refs, "docker.io/library/my-template:1") {
		t.Fatalf("template %+v", end.Template)
	}
	if end.Template.Config.Labels[templates.LabelBaseDigest] != sb.Template.Digest {
		t.Errorf("labels %v, want the base digest %s", end.Template.Config.Labels, sb.Template.Digest)
	}
	got, err := te.tpl.Get("my-template:1")
	if err != nil || got.ID != end.Template.ID {
		t.Fatalf("store: %+v %v", got, err)
	}
	if end.Sandbox == nil || end.Sandbox.Creds != nil {
		t.Fatalf("sandbox of the operation %+v", end.Sandbox)
	}
	if !slices.ContainsFunc(end.Sandbox.Warnings, func(w string) bool {
		return strings.Contains(w, "does not have 2 entries") && strings.Contains(w, "/srv/app.sock") && strings.Contains(w, "/srv/null")
	}) {
		t.Errorf("warnings %q", end.Sandbox.Warnings)
	}

	layer := layerOf(t, te, end.Template)
	want := map[string]string{
		"etc/new.conf":                      "hello",
		"etc/ssl/certs/ca-certificates.crt": "base\n",
		"home/agent/.gitconfig":             "[core]\n\teditor = vim\n",
		"home/agent/.claude/settings.json":  "{}",
		"srv/keep.txt":                      "keep",
		"etc":                               "",
	}
	for name, body := range want {
		if b, ok := layer[name]; !ok || b != body {
			t.Errorf("layer %s = %q (%v), want %q", name, b, ok, body)
		}
	}
	for _, name := range []string{
		"proc/1/status", "tmp/scratch", "run/sandpit/agent.sock", "etc/resolv.conf",
		"home/agent/.bash_history", "root/.zsh_history", "home/agent/.ash_history", "home/agent/.local/share/fish/fish_history",
		"home/agent/.claude/projects/p.json", "home/agent/.claude/.credentials.json",
		"home/agent/project/main.go", "srv/skip/a.txt", "srv/null",
		"etc/docker/certs.d/_default/hosts.toml",
	} {
		if _, ok := layer[name]; ok {
			t.Errorf("the layer has %s", name)
		}
	}

	// The export got the exclusions and the limits.
	o := xd.lastOptions(t)
	for _, p := range []string{"/proc", "/tmp", "/home/agent/.claude/projects", "/home/agent/project", "/srv/skip", "/root/.bash_history"} {
		if !slices.Contains(o.Exclude, p) {
			t.Errorf("export exclusions %q, want %s in them", o.Exclude, p)
		}
	}
	if o.MaxBytes != sb.Resources.DiskBytes || o.MaxEntries != savelayer.DefaultMaxEntries {
		t.Errorf("export limits %d, %d", o.MaxBytes, o.MaxEntries)
	}

	// With include_workspace, the workspace of a mountless sandbox goes
	// into the template.
	end = saveOp(t, te, SaveRequest{Sandbox: "box", Ref: "my-template:2", IncludeWorkspace: true})
	if end.State != OpSucceeded {
		t.Fatalf("save failed: %+v", end.Err)
	}
	if layer := layerOf(t, te, end.Template); layer["home/agent/project/main.go"] != "package main" || layer["srv/skip/a.txt"] != "skip" {
		t.Errorf("layer with the workspace %v", layer)
	}
	if o := xd.lastOptions(t); slices.Contains(o.Exclude, "/home/agent/project") {
		t.Errorf("export exclusions %q have the workspace", o.Exclude)
	}
}

// A sandbox above its disk limit can be saved: a sandbox of that template
// can have a larger limit.
func TestSaveTemplateAboveDiskLimit(t *testing.T) {
	te, xd := newSaveEnv(t)
	sb := te.create(CreateRequest{Agent: "shell", Name: "box", Mode: ModeMountless, Resources: backend.Resources{DiskBytes: 100 << 20}})
	xd.setLayer(reg("etc/new.conf", "hello"))
	xd.setUsage(sb.ID, 300<<20)
	if end := saveOp(t, te, SaveRequest{Sandbox: "box", Ref: "my-template:1"}); end.State != OpSucceeded {
		t.Fatalf("save failed: %+v", end.Err)
	}
	if o := xd.lastOptions(t); o.MaxBytes != 364<<20 {
		t.Errorf("the export limit is %d, want 364 MiB", o.MaxBytes)
	}
}

// A running sandbox needs Stop. With Stop, the manager stops the sandbox
// for the save and starts it again.
func TestSaveTemplateStop(t *testing.T) {
	te, xd := newSaveEnv(t)
	sb := te.create(CreateRequest{Agent: "claude", Name: "box", Mode: ModeMountless, Start: true})
	xd.setLayer(reg("etc/new.conf", "hello"))
	if te.get("box").State != StateRunning {
		t.Fatal("the sandbox does not run")
	}
	_, err := te.m.SaveTemplate(context.Background(), SaveRequest{Sandbox: "box", Ref: "my-template:1"})
	if e := wantCode(t, err, CodeConflict); e.Hint != "Stop it first, or use --stop." {
		t.Errorf("hint %q", e.Hint)
	}

	end := saveOp(t, te, SaveRequest{Sandbox: "box", Ref: "my-template:1", Stop: true})
	if end.State != OpSucceeded {
		t.Fatalf("save failed: %+v", end.Err)
	}
	te.drv.mu.Lock()
	stops := slices.Clone(te.drv.stops)
	te.drv.mu.Unlock()
	if !slices.Contains(stops, sb.ID) {
		t.Errorf("stops %v", stops)
	}
	if n := te.drv.startCount(sb.ID); n != 2 {
		t.Errorf("starts %d, want 2", n)
	}
	if st := te.get("box").State; st != StateRunning {
		t.Errorf("state after the save %s", st)
	}
	if end.Sandbox == nil || end.Sandbox.State != StateRunning {
		t.Errorf("sandbox of the operation %+v", end.Sandbox)
	}

	// A restart that fails is a warning: the template stays.
	te.drv.mu.Lock()
	te.drv.startErr = errors.New("runsc failed")
	te.drv.mu.Unlock()
	end = saveOp(t, te, SaveRequest{Sandbox: "box", Ref: "my-template:2", Stop: true})
	if end.State != OpSucceeded || end.Template == nil {
		t.Fatalf("save %+v, error %+v", end, end.Err)
	}
	if !slices.ContainsFunc(end.Sandbox.Warnings, func(w string) bool { return strings.Contains(w, "did not start again") }) {
		t.Errorf("warnings %q", end.Sandbox.Warnings)
	}
	if _, err := te.tpl.Get("my-template:2"); err != nil {
		t.Error(err)
	}
}

// A layer with secret material fails with a conflict. The error names the
// files and the kinds, never a value, and the store records nothing.
func TestSaveTemplateFindings(t *testing.T) {
	te, xd := newSaveEnv(t)
	const real = "REAL-ANTHROPIC-KEY-123456"
	if err := te.sec.Set(secrets.ScopeGlobal, "anthropic", []byte(real)); err != nil {
		t.Fatal(err)
	}
	const oauthPH = "sk-ant-oat01-sandpit-OAUTHPLACEHOLDERVALUE0123456789"
	te.mi.oauthAll = func() []string { return []string{oauthPH} }
	te.create(CreateRequest{Agent: "claude", Name: "box", Mode: ModeMountless})
	sb := fullSandbox(t, te, "box")
	var ph string
	for _, b := range sb.Creds.Bindings {
		if b.Service == "anthropic" {
			ph = b.Placeholder
		}
	}
	if ph == "" {
		t.Fatalf("no anthropic placeholder: %+v", sb.Creds)
	}
	other := "ghp_sandpit" + strings.Repeat("Ab3", 10) + "xy"
	xd.setLayer(
		reg("etc/ok.conf", "fine"),
		reg("home/agent/.config/tool.json", `{"key":"`+ph+`"}`),
		reg("home/agent/.config/tail.txt", "key ..."+ph[len(ph)-16:]),
		reg("opt/real.txt", "token="+real+"\n"),
		reg("opt/other.txt", other+"\n"),
		reg("opt/oauth.txt", oauthPH),
		reg("opt/"+ph+"/file.txt", "x"),
		reg("opt/excluded/"+ph, "x"),
	)
	end := saveOp(t, te, SaveRequest{Sandbox: "box", Ref: "my-template:1", Exclude: []string{"/opt/excluded"}})
	if end.State != OpFailed || end.Err == nil || end.Err.Code != CodeConflict {
		t.Fatalf("save %+v, error %+v", end, end.Err)
	}
	msg := end.Err.Message
	for _, s := range []string{
		"/home/agent/.config/tool.json (placeholder of the anthropic service)",
		"/home/agent/.config/tail.txt (end of a placeholder of the anthropic service)",
		"/opt/real.txt (secret value of the anthropic service)",
		"/opt/other.txt (placeholder of a sandbox)",
		"/opt/oauth.txt (OAuth placeholder",
		"/opt/(a name with secret material) (placeholder of the anthropic service in the name)",
		"in 6 files",
	} {
		if !strings.Contains(msg, s) {
			t.Errorf("message %q, want %q in it", msg, s)
		}
	}
	for _, s := range []string{ph, ph[len(ph)-16:], real, other, oauthPH, "excluded"} {
		if strings.Contains(msg, s) || strings.Contains(end.Err.Hint, s) {
			t.Errorf("message %q has %q", msg, s)
		}
	}
	if end.Err.Hint != "Remove these files in the sandbox, or exclude them with --exclude PATH." {
		t.Errorf("hint %q", end.Err.Hint)
	}
	if _, err := te.tpl.Get("my-template:1"); !errors.Is(err, templates.ErrNotFound) {
		t.Errorf("the store has the template: %v", err)
	}
	if tmp := tempBlobs(t, te); len(tmp) > 0 {
		t.Errorf("temporary blobs %v", tmp)
	}
}

// At most 20 paths show, and a count of the others.
func TestSaveTemplateManyFindings(t *testing.T) {
	te, xd := newSaveEnv(t)
	te.create(CreateRequest{Agent: "claude", Name: "box", Mode: ModeMountless})
	ph := fullSandbox(t, te, "box").Creds.Bindings[0].Placeholder
	var entries []exportEntry
	for i := range 30 {
		entries = append(entries, reg(fmt.Sprintf("opt/f%02d", i), ph))
	}
	xd.setLayer(entries...)
	end := saveOp(t, te, SaveRequest{Sandbox: "box", Ref: "my-template:1"})
	if end.Err == nil || end.Err.Code != CodeConflict {
		t.Fatalf("save %+v", end)
	}
	if !strings.Contains(end.Err.Message, "in 30 files") || !strings.Contains(end.Err.Message, "/opt/f19 ") ||
		strings.Contains(end.Err.Message, "/opt/f20") || !strings.Contains(end.Err.Message, "and 10 more") {
		t.Errorf("message %q", end.Err.Message)
	}
}

// The checks before the operation: the reference, the exclusions, the
// workspace mode, the backend and the state.
func TestSaveTemplateChecks(t *testing.T) {
	te, _ := newSaveEnv(t)
	ws := workspaceDir(t, "app")
	te.create(CreateRequest{Agent: "shell", Name: "box", Workspace: ws})
	bg := context.Background()
	official, err := officialtemplates.RefFor("claude-code", officialtemplates.DefaultBaseImage())
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		req  SaveRequest
		code string
	}{
		{"no sandbox", SaveRequest{Ref: "x:1"}, CodeInvalid},
		{"unknown sandbox", SaveRequest{Sandbox: "nosuch", Ref: "x:1"}, CodeNotFound},
		{"no ref", SaveRequest{Sandbox: "box"}, CodeInvalid},
		{"blank ref", SaveRequest{Sandbox: "box", Ref: "  "}, CodeInvalid},
		{"bad ref", SaveRequest{Sandbox: "box", Ref: "Bad Ref!"}, CodeInvalid},
		{"oci layout", SaveRequest{Sandbox: "box", Ref: "oci-layout:/tmp/x:1"}, CodeInvalid},
		{"docker archive", SaveRequest{Sandbox: "box", Ref: "docker-archive:/tmp/x.tar"}, CodeInvalid},
		{"digest", SaveRequest{Sandbox: "box", Ref: "x@sha256:" + strings.Repeat("a", 64)}, CodeInvalid},
		{"official name", SaveRequest{Sandbox: "box", Ref: official}, CodeInvalid},
		{"official registry", SaveRequest{Sandbox: "box", Ref: officialtemplates.Registry + "/mine:1"}, CodeInvalid},
		{"base image", SaveRequest{Sandbox: "box", Ref: officialtemplates.DefaultBaseImage()}, CodeInvalid},
		{"relative exclusion", SaveRequest{Sandbox: "box", Ref: "x:1", Exclude: []string{"home/agent"}}, CodeInvalid},
		{"root exclusion", SaveRequest{Sandbox: "box", Ref: "x:1", Exclude: []string{"/"}}, CodeInvalid},
		{"unclean exclusion", SaveRequest{Sandbox: "box", Ref: "x:1", Exclude: []string{"/a/../b"}}, CodeInvalid},
		{"home escape", SaveRequest{Sandbox: "box", Ref: "x:1", Exclude: []string{"~/../etc"}}, CodeInvalid},
		{"home only", SaveRequest{Sandbox: "box", Ref: "x:1", Exclude: []string{"~/"}}, CodeInvalid},
		{"NUL", SaveRequest{Sandbox: "box", Ref: "x:1", Exclude: []string{"/a\x00b"}}, CodeInvalid},
		{"too many", SaveRequest{Sandbox: "box", Ref: "x:1", Exclude: slices.Repeat([]string{"/a"}, maxSaveExcludes+1)}, CodeInvalid},
		{"workspace in direct mode", SaveRequest{Sandbox: "box", Ref: "x:1", IncludeWorkspace: true}, CodeInvalid},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := te.m.SaveTemplate(bg, tc.req)
			e := wantCode(t, err, tc.code)
			if strings.Contains(tc.name, "official") && !strings.Contains(e.Message, "official template") {
				t.Errorf("message %q", e.Message)
			}
		})
	}
	if ref, xerr := te.mi.saveRef(" my-template "); xerr != nil || ref != "docker.io/library/my-template:latest" {
		t.Errorf("saveRef = %q, %v", ref, xerr)
	}
	if ref, xerr := te.mi.saveRef("ghcr.io/me/tool:2"); xerr != nil || ref != "ghcr.io/me/tool:2" {
		t.Errorf("saveRef = %q, %v", ref, xerr)
	}
	if _, xerr := checkSaveExcludes(slices.Repeat([]string{"~/.cache"}, maxSaveExcludes)); xerr != nil {
		t.Errorf("64 exclusions: %v", xerr)
	}
}

// A backend without ChangeExporter cannot save.
func TestSaveTemplateNotImplemented(t *testing.T) {
	te := newTestEnv(t)
	te.create(CreateRequest{Agent: "shell", Name: "box", Workspace: workspaceDir(t, "app")})
	_, err := te.m.SaveTemplate(context.Background(), SaveRequest{Sandbox: "box", Ref: "my-template:1"})
	e := wantCode(t, err, CodeNotImplemented)
	if !strings.Contains(e.Message, "gvisor backend cannot save") {
		t.Errorf("message %q", e.Message)
	}
}

// A cancel stops the export and the commit. The store keeps no part of
// the layer, and a sandbox that the save stopped starts again.
func TestSaveTemplateCancel(t *testing.T) {
	te, xd := newSaveEnv(t)
	sb := te.create(CreateRequest{Agent: "claude", Name: "box", Mode: ModeMountless, Start: true})
	xd.setLayer(reg("etc/a", strings.Repeat("a", 4096)), reg("etc/b", "b"))
	xd.block = true
	op, err := te.m.SaveTemplate(context.Background(), SaveRequest{Sandbox: "box", Ref: "my-template:1", Stop: true})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-xd.started:
	case <-time.After(10 * time.Second):
		t.Fatal("the export did not start")
	}
	if _, err := te.m.CancelOperation(op.ID); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	end := te.wait(op)
	if end.State != OpFailed || end.Err == nil || end.Err.Code != CodeConflict || end.Err.Message != "the operation was cancelled" {
		t.Fatalf("end %+v, error %+v", end, end.Err)
	}
	if _, err := te.tpl.Get("my-template:1"); !errors.Is(err, templates.ErrNotFound) {
		t.Errorf("the store has the template: %v", err)
	}
	if tmp := tempBlobs(t, te); len(tmp) > 0 {
		t.Errorf("temporary blobs %v", tmp)
	}
	if st := te.get("box").State; st != StateRunning {
		t.Errorf("state after the cancel %s", st)
	}
	if n := te.drv.startCount(sb.ID); n != 2 {
		t.Errorf("starts %d, want 2", n)
	}
}

// A daemon stop during a save with Stop starts the sandbox again, so that
// it runs after the restart of the daemon.
func TestSaveTemplateDaemonStop(t *testing.T) {
	te, xd := newSaveEnv(t)
	sb := te.create(CreateRequest{Agent: "claude", Name: "box", Mode: ModeMountless, Start: true})
	xd.setLayer(reg("etc/a", strings.Repeat("a", 4096)), reg("etc/b", "b"))
	xd.block = true
	// As in a real backend, a start stops when its context ends.
	te.drv.mu.Lock()
	te.drv.startDelay = 10 * time.Millisecond
	te.drv.mu.Unlock()
	if _, err := te.m.SaveTemplate(context.Background(), SaveRequest{Sandbox: "box", Ref: "my-template:1", Stop: true}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-xd.started:
	case <-time.After(10 * time.Second):
		t.Fatal("the export did not start")
	}
	te.reopen()
	if got := te.get("box"); got.State != StateRunning {
		t.Errorf("state after the restart %s, error %q", got.State, got.Error)
	}
	if n := te.drv.startCount(sb.ID); n != 2 {
		t.Errorf("starts %d, want 2", n)
	}
}

// A cancel during the stop does not stop the stop half way: the stop
// completes, the save stops after it, and the sandbox starts again.
func TestSaveTemplateCancelAtStop(t *testing.T) {
	te, xd := newSaveEnv(t)
	sb := te.create(CreateRequest{Agent: "claude", Name: "box", Mode: ModeMountless, Start: true})
	xd.setLayer(reg("etc/a", "a"))
	inStop, goOn := make(chan struct{}), make(chan struct{})
	stopCtxErr := make(chan error, 1)
	var once sync.Once
	xd.xmu.Lock()
	xd.stopHook = func(ctx context.Context) {
		once.Do(func() {
			close(inStop)
			<-goOn
			stopCtxErr <- ctx.Err()
		})
	}
	xd.xmu.Unlock()
	op, err := te.m.SaveTemplate(context.Background(), SaveRequest{Sandbox: "box", Ref: "my-template:1", Stop: true})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-inStop:
	case <-time.After(10 * time.Second):
		t.Fatal("the stop did not start")
	}
	if _, err := te.m.CancelOperation(op.ID); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	close(goOn)
	end := te.wait(op)
	if end.State != OpFailed || end.Err == nil || end.Err.Message != "the operation was cancelled" {
		t.Fatalf("end %+v, error %+v", end, end.Err)
	}
	if err := <-stopCtxErr; err != nil {
		t.Errorf("the context of the stop ended with the cancel: %v", err)
	}
	if _, err := te.tpl.Get("my-template:1"); !errors.Is(err, templates.ErrNotFound) {
		t.Errorf("the store has the template: %v", err)
	}
	if st := te.get("box").State; st != StateRunning {
		t.Errorf("state after the cancel %s", st)
	}
	if n := te.drv.startCount(sb.ID); n != 2 {
		t.Errorf("starts %d, want 2", n)
	}
}

// A forced remove stops a save at once, and the sandbox does not start
// again.
func TestSaveTemplateForcedRemove(t *testing.T) {
	te, xd := newSaveEnv(t)
	sb := te.create(CreateRequest{Agent: "claude", Name: "box", Mode: ModeMountless, Start: true})
	xd.setLayer(reg("etc/a", strings.Repeat("a", 4096)), reg("etc/b", "b"))
	xd.block = true
	ctx := context.Background()
	op, err := te.m.SaveTemplate(ctx, SaveRequest{Sandbox: "box", Ref: "my-template:1", Stop: true})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-xd.started:
	case <-time.After(10 * time.Second):
		t.Fatal("the export did not start")
	}
	rm, err := te.m.Remove(ctx, "box", true)
	if err != nil {
		t.Fatal(err)
	}
	if end := te.wait(rm); end.State != OpSucceeded {
		t.Fatalf("remove %+v, error %+v", end, end.Err)
	}
	end := te.wait(op)
	if end.State != OpFailed || end.Err == nil || end.Err.Code != CodeConflict || !strings.Contains(end.Err.Message, "being removed") {
		t.Fatalf("save %+v, error %+v", end, end.Err)
	}
	if n := te.drv.startCount(sb.ID); n != 1 {
		t.Errorf("starts %d, want 1", n)
	}
	if _, err := te.m.Get(ctx, "box"); err == nil {
		t.Error("the sandbox is still there")
	}
	if _, err := te.tpl.Get("my-template:1"); !errors.Is(err, templates.ErrNotFound) {
		t.Errorf("the store has the template: %v", err)
	}
	if tmp := tempBlobs(t, te); len(tmp) > 0 {
		t.Errorf("temporary blobs %v", tmp)
	}
}

// savePath and saveText never show a value, also when they cut a long
// path or text.
func TestSavePathText(t *testing.T) {
	const ph = "sk-ant-sandpit-ABCDEFGHIJKLMNOPQRSTUVWXYZ012345"
	sc := savelayer.NewScanner([]savelayer.Pattern{{Name: "placeholder", Value: []byte(ph)}})
	const mask = "/(a name with secret material)"
	for _, tc := range []struct{ in, want string }{
		{"/opt/" + ph + "/f", "/opt" + mask},
		{"/" + ph, mask},
		{"/opt/a/x" + ph + "y/b", "/opt/a" + mask},
		{"/opt/plain", "/opt/plain"},
	} {
		if got := savePath(sc, tc.in); got != tc.want {
			t.Errorf("savePath(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	for _, p := range []string{
		// The value starts just before the cut of the path.
		"/x/" + strings.Repeat("a", maxShownSavePath-15) + "/" + ph,
		"/opt/" + strings.Repeat("d/", 300) + ph + "/f",
	} {
		got := savePath(sc, p)
		if strings.Contains(got, "sk-ant") || !strings.HasSuffix(got, mask) || len(got) > maxShownSavePath+len(mask)+3 {
			t.Errorf("savePath of a long path = %q", got)
		}
	}
	if got := savePath(sc, "/opt/"+strings.Repeat("a", 2*maxShownSavePath)); len(got) > maxShownSavePath+len("...") {
		t.Errorf("savePath did not cut a long path: %d bytes", len(got))
	}
	text := "bad entry " + strings.Repeat("e", maxErrText-20) + ph
	if got := saveText(sc, text); strings.Contains(got, "sk-ant") || strings.Contains(got, "eee") {
		t.Errorf("saveText = %q", got)
	}
	if got := saveText(sc, "bad entry\x00 /opt/x"); got != "bad entry  /opt/x" {
		t.Errorf("saveText = %q", got)
	}
}

// The errors of the export and of the filter.
func TestSaveTemplateErrors(t *testing.T) {
	te, xd := newSaveEnv(t)
	te.create(CreateRequest{Agent: "claude", Name: "box", Mode: ModeMountless})

	xd.setLayer(reg("etc/a", "a"))
	xd.exportErr = fmt.Errorf("upper layer: %w", overlay.ErrRedirect)
	end := saveOp(t, te, SaveRequest{Sandbox: "box", Ref: "my-template:1"})
	if end.Err == nil || end.Err.Code != CodeConflict || !strings.Contains(end.Err.Message, "renamed a template folder") {
		t.Errorf("redirect: %+v", end.Err)
	}

	xd.exportErr = errors.New("sandpit-vmm export failed")
	end = saveOp(t, te, SaveRequest{Sandbox: "box", Ref: "my-template:1"})
	if end.Err == nil || end.Err.Code != CodeInternal || !strings.Contains(end.Err.Message, "cannot export the changes of sandbox box") {
		t.Errorf("export error: %+v", end.Err)
	}

	xd.exportErr = nil
	xd.setLayer(reg("etc/a", "a"), reg("../escape", "x"))
	end = saveOp(t, te, SaveRequest{Sandbox: "box", Ref: "my-template:1"})
	if end.Err == nil || end.Err.Code != CodeConflict || !strings.Contains(end.Err.Message, "not a valid image layer") {
		t.Errorf("invalid layer: %+v", end.Err)
	}

	// Too little free disk space.
	te.mi.diskFree = func(string) (int64, error) { return 1 << 20, nil }
	xd.setLayer(reg("etc/a", "a"))
	end = saveOp(t, te, SaveRequest{Sandbox: "box", Ref: "my-template:1"})
	if end.Err == nil || end.Err.Code != CodeUnavailable || !strings.Contains(end.Err.Message, "not enough free disk space") {
		t.Errorf("free space: %+v", end.Err)
	}
	if _, err := te.tpl.Get("my-template:1"); !errors.Is(err, templates.ErrNotFound) {
		t.Errorf("the store has the template: %v", err)
	}
	if tmp := tempBlobs(t, te); len(tmp) > 0 {
		t.Errorf("temporary blobs %v", tmp)
	}
}

// The exclusions: system paths, history files, mounts, shadow folders, the
// workspace of a mountless sandbox, the state paths of the agent, the
// label of the base and the request.
func TestSaveExcludes(t *testing.T) {
	m := &manager{uid: 1000, gid: 1000}
	base := &templates.Template{Config: templates.ImageConfig{Labels: map[string]string{
		templates.LabelSaveExclude: `["/opt/cache", "~/.npm", "relative", "/", "~/../x", "/a/../b"]`,
	}}}
	sb := &Sandbox{
		Name: "box", Agent: "claude", Mode: ModeMountless, Workdir: "/home/agent/project",
		Mounts:  []backend.Mount{{Source: "/host/data", Destination: "/data"}},
		Shadows: []string{"/w/node_modules"},
	}
	out := m.saveExcludes(sb, base, SaveRequest{}, []string{"/srv/extra", "~/.cache"})
	for _, p := range []string{
		"/proc", "/run/sandpit-ssh", "/run/sandpit-browser", "/run/sandpit-review", "/run/sandbox", "/etc/hosts",
		"/home/agent/.bash_history", "/root/.viminfo", "/data", "/w/node_modules", "/home/agent/project",
		"/home/agent/.claude/projects", "/root/.claude/.credentials.json", "/opt/cache", "/home/agent/.npm",
		"/srv/extra", "/home/agent/.cache", "/root/.cache",
	} {
		if !slices.Contains(out, p) {
			t.Errorf("exclusions %q, want %s in them", out, p)
		}
	}
	if !slices.IsSorted(out) || len(slices.Compact(slices.Clone(out))) != len(out) {
		t.Errorf("exclusions not sorted or with duplicates: %q", out)
	}
	for _, p := range out {
		if !path.IsAbs(p) || path.Clean(p) != p || p == "/" {
			t.Errorf("bad exclusion %q", p)
		}
	}
	for _, p := range []string{"relative", "/", "/x", "/b", "/host/data"} {
		if slices.Contains(out, p) {
			t.Errorf("exclusions have %q", p)
		}
	}
	if out := m.saveExcludes(sb, base, SaveRequest{IncludeWorkspace: true}, nil); slices.Contains(out, "/home/agent/project") {
		t.Error("include_workspace kept the workdir in the exclusions")
	}
	sb.Agent, sb.Mode = "codex", ModeClone
	sb.Clone = &CloneState{Path: "/src/app"}
	out = m.saveExcludes(sb, nil, SaveRequest{}, nil)
	for _, p := range []string{"/src/app", "/home/agent/.codex/auth.json"} {
		if !slices.Contains(out, p) {
			t.Errorf("clone exclusions %q, want %s in them", out, p)
		}
	}
	if labelExcludes(map[string]string{templates.LabelSaveExclude: `{"a": 1}`}) != nil {
		t.Error("an object label gave exclusions")
	}
}

// The pipeline: the first step that fails on its own gives the error.
func TestSavePipeline(t *testing.T) {
	ctx := context.Background()
	sc := savelayer.NewScanner(nil)
	tarOf := func(names ...string) []byte {
		var b bytes.Buffer
		tw := tar.NewWriter(&b)
		for _, n := range names {
			_ = tw.WriteHeader(&tar.Header{Name: n, Typeflag: tar.TypeReg, Mode: 0o644, Size: 1})
			_, _ = tw.Write([]byte("x"))
		}
		_ = tw.Close()
		return b.Bytes()
	}
	export := func(data []byte, err error) func(context.Context, io.Writer) (backend.ExportStats, error) {
		return func(_ context.Context, w io.Writer) (backend.ExportStats, error) {
			if _, werr := w.Write(data); werr != nil {
				return backend.ExportStats{}, fmt.Errorf("write: %w", werr)
			}
			return backend.ExportStats{}, err
		}
	}
	filter := func(ctx context.Context, r io.Reader, w io.Writer) (savelayer.Result, error) {
		return savelayer.Filter(ctx, r, w, savelayer.Options{Scanner: sc})
	}
	readAll := func(_ context.Context, r io.Reader) (*templates.Template, error) {
		if _, err := io.Copy(io.Discard, r); err != nil {
			return nil, fmt.Errorf("write the layer: %w", err)
		}
		return &templates.Template{ID: "new"}, nil
	}
	big := tarOf(slices.Collect(func(yield func(string) bool) {
		for i := range 2000 {
			if !yield(fmt.Sprintf("f%04d", i)) {
				return
			}
		}
	})...)

	// Success.
	r := runSavePipeline(ctx, saveSteps{export: export(tarOf("a"), nil), filter: filter, commit: readAll})
	if err := saveResultError(ctx, "box", sc, r); err != nil || r.tpl == nil {
		t.Fatalf("success: %v %+v", err, r)
	}
	// A commit that fails at once stops the filter and the export.
	r = runSavePipeline(ctx, saveSteps{export: export(big, nil), filter: filter, commit: func(context.Context, io.Reader) (*templates.Template, error) {
		return nil, errors.New("the base is gone")
	}})
	if err := saveResultError(ctx, "box", sc, r); err == nil || !strings.Contains(err.Error(), "the base is gone") {
		t.Errorf("commit error: %v", err)
	}
	// An export that fails after a complete layer: no template.
	r = runSavePipeline(ctx, saveSteps{export: export(tarOf("a"), errors.New("exit status 1")), filter: filter, commit: readAll})
	if err := saveResultError(ctx, "box", sc, r); err == nil || !strings.Contains(err.Error(), "exit status 1") {
		t.Errorf("export error: %v %+v", err, r)
	}
	// A filter that fails stops the export; its error shows.
	r = runSavePipeline(ctx, saveSteps{export: export(append(tarOf("../x"), big...), nil), filter: filter, commit: readAll})
	err := saveResultError(ctx, "box", sc, r)
	var xerr *Error
	if !errors.As(err, &xerr) || xerr.Code != CodeConflict || !strings.Contains(xerr.Message, "not a valid image layer") {
		t.Errorf("filter error: %v", err)
	}
	// The store recorded the template before the context ended: the save
	// succeeded.
	ended, cancel := context.WithCancel(ctx)
	cancel()
	if err := saveResultError(ended, "box", sc, saveResult{tpl: &templates.Template{ID: "new"}}); err != nil {
		t.Errorf("a recorded template and a context that ended: %v", err)
	}
	if err := saveResultError(ended, "box", sc, saveResult{commitErr: context.Canceled}); err == nil {
		t.Error("a commit that failed and a context that ended: no error")
	}
}

// FuzzSaveExcludes checks the parser of the label
// templates.LabelSaveExclude and of the request paths: each path that it
// keeps gives clean absolute exclusions that savelayer accepts.
func FuzzSaveExcludes(f *testing.F) {
	f.Add(`["/opt/cache","~/.npm"]`)
	f.Add(`["relative","/","~/../x","~//x","/a/../b","~/"]`)
	f.Add(`{"a":1}`)
	f.Add(`[1,2]`)
	f.Add("[\"/a\\u0000b\"]")
	m := &manager{uid: 1000, gid: 1000}
	f.Fuzz(func(t *testing.T, v string) {
		labels := map[string]string{templates.LabelSaveExclude: v}
		list := labelExcludes(labels)
		if len(list) > maxLabelExcludes {
			t.Fatalf("%d paths", len(list))
		}
		for _, p := range list {
			if !validSavePath(p) {
				t.Fatalf("label path %q is not valid", p)
			}
		}
		if len(list) <= maxSaveExcludes {
			if _, xerr := checkSaveExcludes(list); xerr != nil {
				t.Fatalf("checkSaveExcludes(%q): %v", list, xerr)
			}
		}
		req := strings.Split(v, "\n")
		if len(req) > maxSaveExcludes {
			req = req[:maxSaveExcludes]
		}
		extra, xerr := checkSaveExcludes(req)
		if xerr != nil {
			extra = nil
		}
		sb := &Sandbox{Name: "box", Agent: "claude", Mode: ModeMountless, Workdir: "/home/agent/project"}
		ex := m.saveExcludes(sb, &templates.Template{Config: templates.ImageConfig{Labels: labels}}, SaveRequest{}, extra)
		for _, p := range ex {
			if !path.IsAbs(p) || path.Clean(p) != p || p == "/" || len(p) > savelayer.MaxPath {
				t.Fatalf("bad exclusion %q", p)
			}
		}
		var empty bytes.Buffer
		_ = tar.NewWriter(&empty).Close()
		if _, err := savelayer.Filter(context.Background(), &empty, io.Discard, savelayer.Options{Exclude: ex}); err != nil {
			t.Fatalf("savelayer refuses the exclusions: %v", err)
		}
	})
}
