package cli

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/hostcreds"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// remoteURL is the remote host of a mappedHarness: an ssh:// host whose
// daemon is the fake of the harness.
const remoteURL = "ssh://me@build.example"

// mappedHarness is a harness whose CLI reaches remote hosts (ssh:// and
// tcp:// URLs) through the sockets of fakes, with no ssh program and no
// TLS. The saved hosts keep their credentials in a memory store. The
// daemon of the CLI is the fake of the harness at remoteURL.
type mappedHarness struct {
	*harness
	secrets secrets.Store
	mu      sync.Mutex
	hosts   map[string]*clienttest.Server
	// terminal, if set, replaces the terminal of the harness.
	terminal Terminal
}

func newMappedHarness(t *testing.T) *mappedHarness {
	t.Helper()
	mh := &mappedHarness{harness: newHarness(t), secrets: secrets.NewMemory(), hosts: map[string]*clienttest.Server{}}
	mh.mapHost(remoteURL, mh.srv)
	mh.env[client.EnvHost] = remoteURL
	return mh
}

// mapHost sends the requests of the CLI to the host URL u to the fake srv.
func (mh *mappedHarness) mapHost(u string, srv *clienttest.Server) {
	mh.t.Helper()
	n, err := hostcreds.NormalURL(u)
	if err != nil {
		mh.t.Fatal(err)
	}
	mh.mu.Lock()
	defer mh.mu.Unlock()
	mh.hosts[n] = srv
}

// saveHost saves a remote host with a token, as sandpit host add does.
func (mh *mappedHarness) saveHost(name, u, token string) {
	mh.t.Helper()
	hs := hostcreds.New(mh.paths.HostsFile(), func() (secrets.Store, error) { return mh.secrets, nil })
	if _, err := hs.Add(hostcreds.Host{Name: name, URL: u, Scope: string(api.TokenScopeAdmin)}, hostcreds.Credentials{Token: token}); err != nil {
		mh.t.Fatal(err)
	}
}

// socketClient is an HTTP client that connects to the Unix socket p for
// each request. It speaks plain HTTP also for an https:// URL (a tcp://
// host), so the fake needs no TLS.
func socketClient(p string) *http.Client {
	dial := func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", p)
	}
	return &http.Client{Transport: &http.Transport{DialContext: dial, DialTLSContext: dial}}
}

// newClient is the NewClientOptions of the CLI of mh.
func (mh *mappedHarness) newClient(host string, opts ...client.Option) (*client.Client, error) {
	all := []client.Option{client.WithPollInterval(2*time.Millisecond, 10*time.Millisecond)}
	if n, err := hostcreds.NormalURL(host); err == nil {
		mh.mu.Lock()
		srv := mh.hosts[n]
		mh.mu.Unlock()
		if srv != nil {
			all = append(all, client.WithHTTPClient(socketClient(srv.Socket)))
		}
	}
	return client.New(host, append(all, opts...)...)
}

func (mh *mappedHarness) run(args ...string) int {
	mh.t.Helper()
	mh.stdout.mu.Lock()
	mh.stdout.buf.Reset()
	mh.stdout.mu.Unlock()
	mh.stderr.mu.Lock()
	mh.stderr.buf.Reset()
	mh.stderr.mu.Unlock()
	d := mh.deps()
	d.HostSecrets = func(paths.Paths) (secrets.Store, error) { return mh.secrets, nil }
	d.NewClient = func(host string) (*client.Client, error) { return mh.newClient(host) }
	d.NewClientOptions = mh.newClient
	if mh.terminal != nil {
		d.Terminal = mh.terminal
	}
	a := newApp(d)
	if mh.probes != nil {
		a.probes = mh.probes
	}
	root := a.rootCmd()
	root.SetArgs(args)
	return a.report(root.Execute())
}

func (mh *mappedHarness) mustRun(want int, args ...string) {
	mh.t.Helper()
	if got := mh.run(args...); got != want {
		mh.t.Fatalf("sandpit %s: exit %d, want %d\nstdout: %s\nstderr: %s", strings.Join(args, " "), got, want, mh.out(), mh.errs())
	}
}

// createBody returns the body of the last sandbox create.
func (mh *mappedHarness) createBody() api.SandboxCreate {
	mh.t.Helper()
	var c api.SandboxCreate
	mh.body("POST", "/v1/sandboxes", &c)
	return c
}

// TestRemoteRules checks the rules of the commands that read host paths
// or need the computer of the daemon, for a daemon on a remote host.
func TestRemoteRules(t *testing.T) {
	for _, tc := range []struct {
		name  string
		args  []string
		setup func(mh *mappedHarness)
		code  int
		// stderr and stdout have these texts.
		stderr, stdout []string
		check          func(t *testing.T, mh *mappedHarness)
	}{
		{
			name: "run relative PATH", args: []string{"run", "shell", "src/app"}, code: exitSandpit,
			stderr: []string{`PATH "src/app" is not an absolute path on the server`},
		},
		{
			name: "create PATH with ~", args: []string{"create", "shell", "~/src/app"}, code: exitSandpit,
			stderr: []string{"the CLI cannot expand ~ on the server"},
		},
		{
			name: "create with no PATH", args: []string{"create", "shell", "--name", "s1", "--no-start"},
			stderr: []string{"The daemon is on a remote host and you gave no PATH, so the sandbox is mountless."},
			check: func(t *testing.T, mh *mappedHarness) {
				c := mh.createBody()
				if c.Mode == nil || *c.Mode != api.Mountless || c.Workspace != nil {
					t.Errorf("create body %+v", c)
				}
			},
		},
		{
			name: "create --mode direct with no PATH", args: []string{"create", "shell", "--mode", "direct"}, code: exitSandpit,
			stderr: []string{"--mode direct needs a workspace: on a remote host, give the path of a folder on the server as PATH"},
		},
		{
			name: "create --worktree with no PATH", args: []string{"create", "shell", "--worktree", "feat"}, code: exitSandpit,
			stderr: []string{"--worktree needs a workspace"},
		},
		{
			// The folder is on the server, so the CLI does not look for
			// it here.
			name: "create server PATH", args: []string{"create", "shell", "/srv/nowhere/app/../app", "/srv/nowhere/data", "--name", "s1", "--no-start"},
			check: func(t *testing.T, mh *mappedHarness) {
				c := mh.createBody()
				if c.Workspace == nil || *c.Workspace != "/srv/nowhere/app" || c.Mounts == nil || len(*c.Mounts) != 1 || (*c.Mounts)[0].Source != "/srv/nowhere/data" {
					t.Errorf("create body %+v", c)
				}
			},
		},
		{
			name: "create --worktree with a server PATH", args: []string{"create", "shell", "/srv/nowhere/repo", "--worktree", "feat", "--name", "s1", "--no-start"},
			check: func(t *testing.T, mh *mappedHarness) {
				c := mh.createBody()
				if c.Workspace == nil || *c.Workspace != "/srv/nowhere/repo" || c.Worktree == nil || *c.Worktree != "feat" {
					t.Errorf("create body %+v", c)
				}
			},
		},
		{
			name: "create relative --mount", args: []string{"create", "shell", "/srv/nowhere/app", "--mount", "data:/data"}, code: exitSandpit,
			stderr: []string{`--mount source "data" is not an absolute path on the server`},
		},
		{
			name: "create server --mount", args: []string{"create", "shell", "/srv/nowhere/app", "--mount", "/srv/nowhere/data:/data:ro", "--name", "s1", "--no-start"},
			check: func(t *testing.T, mh *mappedHarness) {
				c := mh.createBody()
				if c.Mounts == nil || len(*c.Mounts) != 1 || (*c.Mounts)[0].Source != "/srv/nowhere/data" || (*c.Mounts)[0].Destination != "/data" {
					t.Errorf("create body %+v", c)
				}
			},
		},
		{
			name: "create --ssh-key file here", args: []string{"create", "shell", "--ssh-key", "~/.ssh/id_ed25519.pub"}, code: exitSandpit,
			stderr: []string{`--ssh-key "~/.ssh/id_ed25519.pub"`},
		},
		{
			name: "create relative kit path", args: []string{"create", "shell", "--kit-ssh-known-hosts", "known_hosts"}, code: exitSandpit,
			stderr: []string{`--kit-ssh-known-hosts "known_hosts" is not an absolute path on the server`},
		},
		{
			name: "env up", args: []string{"env", "up"}, code: exitSandpit,
			stderr: []string{"environment files are on this computer; run sandpit env up on the server"},
		},
		{
			name: "env down", args: []string{"env", "down", "--rm"}, code: exitSandpit,
			stderr: []string{"environment files are on this computer; run sandpit env down on the server"},
		},
		{
			name: "secret login --method browser", args: []string{"secret", "login", "anthropic", "--method", "browser"}, code: exitSandpit,
			stderr: []string{"a browser login does not work with a remote host", "Use --method manual or --method device"},
			check: func(t *testing.T, mh *mappedHarness) {
				if n := len(mh.srv.RequestsTo("POST", "/v1/secrets/global/anthropic/login")); n != 0 {
					t.Errorf("%d login requests", n)
				}
			},
		},
		{
			name: "port publish", args: []string{"port", "publish", "box", "8080:3000"},
			setup: func(mh *mappedHarness) {
				mh.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "shell"})
			},
			stdout: []string{"127.0.0.1:8080 -> 3000/tcp"},
			stderr: []string{"so the port opens on the server, not on this computer"},
		},
		{
			name: "daemon start", args: []string{"daemon", "start"}, code: exitSandpit,
			stderr: []string{"manages only the local daemon", "run the command on the server"},
		},
		{
			name: "doctor", args: []string{"doctor"},
			stdout: []string{
				"The daemon is on a remote host, so doctor checks only the connection to it.",
				"Hint: Run sandpit doctor on the server for the host checks.",
				"version 0.1.0-fake at ssh://me@build.example",
				"the admin scope",
			},
			check: func(t *testing.T, mh *mappedHarness) {
				// No host check runs: doctor reads no file and runs no
				// program of this computer.
				for _, s := range []string{"runsc", "subuid", "ssh agent", "secret store"} {
					if strings.Contains(strings.ToLower(mh.out()), s) {
						t.Errorf("doctor runs the host check %q:\n%s", s, mh.out())
					}
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mh := newMappedHarness(t)
			if tc.setup != nil {
				tc.setup(mh)
			}
			if got := mh.run(tc.args...); got != tc.code {
				t.Fatalf("exit %d, want %d\nstdout: %s\nstderr: %s", got, tc.code, mh.out(), mh.errs())
			}
			for _, s := range tc.stderr {
				if !strings.Contains(mh.errs(), s) {
					t.Errorf("stderr has no %q:\n%s", s, mh.errs())
				}
			}
			for _, s := range tc.stdout {
				if !strings.Contains(mh.out(), s) {
					t.Errorf("stdout has no %q:\n%s", s, mh.out())
				}
			}
			if tc.check != nil {
				tc.check(t, mh)
			}
		})
	}
}

// The local daemon keeps the rules of this computer.
func TestRemoteRulesLocal(t *testing.T) {
	h := newHarness(t)
	h.wd = h.workspace("proj")
	h.mustRun(0, "create", "shell", "--name", "s1", "--no-start")
	var c api.SandboxCreate
	h.body("POST", "/v1/sandboxes", &c)
	if c.Workspace == nil || *c.Workspace != h.wd || strings.Contains(h.errs(), "mountless") {
		t.Errorf("create body %+v, stderr %q", c, h.errs())
	}
	h.wd = filepath.Dir(h.wd)
	h.mustRun(0, "create", "shell", "proj", "--name", "s2", "--no-start")
	h.body("POST", "/v1/sandboxes", &c)
	if c.Workspace == nil || *c.Workspace != filepath.Join(h.wd, "proj") {
		t.Errorf("create body %+v", c)
	}
	h.mustRun(0, "port", "publish", "s1", "8080:3000")
	if strings.Contains(h.errs(), "server") {
		t.Errorf("stderr = %q", h.errs())
	}
}

// remote() reads --host, SANDPIT_HOST, the current host and the saved
// hosts, and does not connect.
func TestRemoteRulesHostValue(t *testing.T) {
	mh := newMappedHarness(t)
	mh.saveHost("build", remoteURL, "sandpit_tok_1")
	for _, tc := range []struct {
		host, env string
		want      bool
	}{
		{"", "", false},
		{"local", remoteURL, false},
		{"", remoteURL, true},
		{"build", "", true},
		{"", "build", true},
		{"tcp://192.0.2.1:7443", "", true},
		{"unix:///run/sandpit.sock", remoteURL, false},
		{"nosuch", "", false},
	} {
		d := mh.deps()
		d.HostSecrets = func(paths.Paths) (secrets.Store, error) { return mh.secrets, nil }
		d.Getenv = func(k string) string {
			if k == client.EnvHost {
				return tc.env
			}
			return mh.env[k]
		}
		a := newApp(d)
		a.host = tc.host
		if got := a.remote(); got != tc.want {
			t.Errorf("--host %q, SANDPIT_HOST %q: remote %v, want %v", tc.host, tc.env, got, tc.want)
		}
	}
	if n := len(mh.srv.Requests); n != 0 {
		t.Errorf("%d requests", n)
	}
}

// A secret value in a file on this computer goes to the remote daemon in
// one request, and never into the output.
func TestRemoteSecretFromFile(t *testing.T) {
	const value = "ghp_fromfile0123456789"
	mh := newMappedHarness(t)
	dir := t.TempDir()
	file := filepath.Join(dir, "github")
	if err := os.WriteFile(file, []byte(value+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mh.mustRun(0, "secret", "set", "github", "--from-file", file)
	if got := secretValue(mh.harness, "global/github"); got != value {
		t.Fatalf("stored %q", got)
	}
	// The first request only checks the name, and has no value.
	puts := mh.srv.RequestsTo("PUT", "/v1/secrets/global/github")
	if len(puts) != 2 || puts[0].Query != "dry_run=true" || strings.Contains(string(puts[0].Body), value) || puts[1].Query != "" {
		t.Fatalf("PUT requests %+v", puts)
	}
	var body api.SecretValue
	if err := json.Unmarshal(puts[1].Body, &body); err != nil || body.Value != value {
		t.Errorf("body %v", err)
	}
	noValue(t, mh.harness, value)

	// A custom secret, from a file with a relative path.
	mh.wd = dir
	mh.mustRun(0, "secret", "set-custom", "apikey", "--host", "api.example.com", "--from-file", "github")
	if got := secretValue(mh.harness, "global/apikey"); got != value {
		t.Errorf("custom stored %q", got)
	}
	noValue(t, mh.harness, value)

	// The errors name the file, not the value.
	big := filepath.Join(dir, "big")
	if err := os.WriteFile(big, []byte(value+strings.Repeat("x", maxSecret)), 0o600); err != nil {
		t.Fatal(err)
	}
	empty := filepath.Join(dir, "empty")
	if err := os.WriteFile(empty, []byte("\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args []string
		code int
		want string
	}{
		{[]string{"secret", "set", "github", "--from-file", big}, exitSandpit, "the secret in " + big + " is longer than"},
		{[]string{"secret", "set", "github", "--from-file", empty}, exitSandpit, "the secret is empty"},
		{[]string{"secret", "set", "github", "--from-file", filepath.Join(dir, "nosuch")}, exitSandpit, "read the secret file " + filepath.Join(dir, "nosuch")},
		{[]string{"secret", "set", "github", "--from-file", dir}, exitSandpit, "is not a file"},
		{[]string{"secret", "set", "github", "--from-file", file, "--value-stdin"}, exitSandpit, "not both"},
		{[]string{"secret", "set", "github", "--from-file", ""}, exitSandpit, "--from-file needs the path of a file"},
		{[]string{"secret", "set", "anthropic", "--oauth", "--from-file", file}, exitSandpit, "--oauth runs a login and takes no value"},
	} {
		if code := mh.run(tc.args...); code != tc.code || !strings.Contains(mh.errs(), tc.want) {
			t.Errorf("%q: exit %d, stderr %q", tc.args, code, mh.errs())
		}
		noValue(t, mh.harness, value)
	}
	n := 0
	for _, r := range mh.srv.RequestsTo("PUT", "/v1/secrets/global/github") {
		if r.Query == "" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d PUT requests with a value after the errors", n)
	}
}

// On a remote host, template pull reads an archive or an OCI layout here
// and sends it with a template import.
func TestRemoteTemplatePullUpload(t *testing.T) {
	mh := newMappedHarness(t)
	dir := t.TempDir()
	archive := filepath.Join(dir, "img.tar")
	if err := os.WriteFile(archive, tarOf(t, ent{name: "manifest.json", body: `[{"Config":"c.json","RepoTags":["my-tools:1"],"Layers":[]}]`}), 0o644); err != nil {
		t.Fatal(err)
	}
	mh.mustRun(0, "template", "pull", "docker-archive:"+archive)
	imports := mh.srv.Imports()
	if len(imports) != 1 || imports[0].Format != api.ImportTemplateParamsFormatDockerArchive || imports[0].Tag != "" || imports[0].Ref != "docker.io/library/my-tools:1" {
		t.Fatalf("imports %+v", imports)
	}
	if !strings.Contains(mh.errs(), "This computer sends the image to the server.") {
		t.Errorf("stderr = %q", mh.errs())
	}
	mh.srv.Lock()
	pulls := len(mh.srv.Pulls)
	mh.srv.Unlock()
	if pulls != 0 {
		t.Errorf("%d pulls on the server", pulls)
	}

	// --tag names the template.
	mh.mustRun(0, "template", "pull", "--tag", "team/tools:2", "docker-archive:"+archive)
	if imports := mh.srv.Imports(); len(imports) != 2 || imports[1].Tag != "team/tools:2" {
		t.Fatalf("imports %+v", imports)
	}

	// An OCI layout with two images: the tag selects one.
	st := newFakeStore(t)
	layout, err := filepath.EvalSymlinks(filepath.Join(st.dir, "layout"))
	if err != nil {
		t.Fatal(err)
	}
	entry := func(name, ref string) string {
		a := map[string]string{"org.opencontainers.image.ref.name": ref}
		if name != "" {
			a["io.containerd.image.name"] = name
		}
		raw, err := json.Marshal(map[string]any{"mediaType": "application/vnd.oci.image.manifest.v1+json", "digest": st.manifest, "size": len(st.raw), "annotations": a})
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	index := `{"schemaVersion":2,"manifests":[` + entry("registry.example.com/team/a:1", "a") + "," + entry("registry.example.com/team/b:1", "b") + `]}`
	if err := os.WriteFile(filepath.Join(layout, "index.json"), []byte(index), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := mh.run("template", "pull", "oci-layout:"+layout); code != 125 || !strings.Contains(mh.errs(), "the layout has 2 images") || !strings.Contains(mh.errs(), "oci-layout:"+layout+":<tag>") {
		t.Errorf("two images: exit %d, stderr %q", code, mh.errs())
	}
	if code := mh.run("template", "pull", "oci-layout:"+layout+":c"); code != 125 || !strings.Contains(mh.errs(), `no image with the tag "c" (tags: a, b)`) {
		t.Errorf("no such tag: exit %d, stderr %q", code, mh.errs())
	}
	mh.mustRun(0, "template", "pull", "oci-layout:"+layout+":b")
	imports = mh.srv.Imports()
	if len(imports) != 3 || imports[2].Format != api.ImportTemplateParamsFormatOciLayout || imports[2].Ref != "registry.example.com/team/b:1" {
		t.Fatalf("imports %+v", imports)
	}
	// The stream has only the selected image in index.json, and the
	// blobs. (The fake does not record a tar body, so write the stream
	// again here.)
	sel, named, err := selectLayoutImage([]byte(index), "b")
	if err != nil || !named {
		t.Fatalf("select: %v %v", named, err)
	}
	var stream bytes.Buffer
	if err := writeLayoutUpload(&stream, layout, sel, func(p, reason string) { t.Errorf("skipped %s: %s", p, reason) }); err != nil {
		t.Fatal(err)
	}
	names := tarNames(t, stream.Bytes())
	if len(names) < 3 || names[0] != `oci-layout={"imageLayoutVersion":"1.0.0"}` || !strings.Contains(names[1], "team/b:1") || strings.Contains(names[1], "team/a:1") {
		t.Errorf("stream %q", names)
	}
	for _, d := range []string{st.manifest, st.config, st.layer} {
		if !slices.ContainsFunc(names, func(n string) bool { return strings.HasPrefix(n, "blobs/sha256/"+strings.TrimPrefix(d, "sha256:")+"=") }) {
			t.Errorf("the stream has no blob %s: %q", d, names)
		}
	}

	// A layout image with no name needs --tag.
	if err := os.WriteFile(filepath.Join(layout, "index.json"), []byte(`{"schemaVersion":2,"manifests":[`+entry("", "1")+`]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := mh.run("template", "pull", "oci-layout:"+layout); code != 125 || !strings.Contains(mh.errs(), "has no name") || !strings.Contains(mh.errs(), "--tag NAME") {
		t.Errorf("no name: exit %d, stderr %q", code, mh.errs())
	}
	mh.mustRun(0, "template", "pull", "--tag", "my-layout:1", "oci-layout:"+layout)
	if imports := mh.srv.Imports(); len(imports) != 4 || imports[3].Tag != "my-layout:1" {
		t.Fatalf("imports %+v", imports)
	}

	// --tag works only with a file reference.
	if code := mh.run("template", "pull", "--tag", "x:1", "registry.example.com/team/a:1"); code != exitSandpit || !strings.Contains(mh.errs(), "--tag works only with") {
		t.Errorf("registry --tag: exit %d, stderr %q", code, mh.errs())
	}
	// A missing file.
	if code := mh.run("template", "pull", "docker-archive:"+filepath.Join(dir, "nosuch.tar")); code == 0 {
		t.Errorf("missing archive: exit 0")
	}
}

// The local daemon reads a file reference itself, unless --tag asks the
// CLI to send it.
func TestTemplatePullLocalFile(t *testing.T) {
	h := newHarness(t)
	dir := t.TempDir()
	archive := filepath.Join(dir, "img.tar")
	if err := os.WriteFile(archive, tarOf(t, ent{name: "manifest.json", body: `[{"Config":"c.json","RepoTags":["my-tools:1"],"Layers":[]}]`}), 0o644); err != nil {
		t.Fatal(err)
	}
	h.mustRun(0, "template", "pull", "docker-archive:"+archive)
	h.srv.Lock()
	pulls := append([]string(nil), h.srv.Pulls...)
	h.srv.Unlock()
	if len(pulls) != 1 || len(h.srv.Imports()) != 0 {
		t.Fatalf("pulls %q, imports %+v", pulls, h.srv.Imports())
	}
	h.mustRun(0, "template", "pull", "--tag", "other:1", "docker-archive:"+archive)
	if imports := h.srv.Imports(); len(imports) != 1 || imports[0].Tag != "other:1" {
		t.Fatalf("imports %+v", imports)
	}
	if strings.Contains(h.errs(), "server") {
		t.Errorf("stderr = %q", h.errs())
	}
}

// testBundle makes a client bundle for the tcp:// host u whose client
// certificate ends at notAfter.
func testBundle(t *testing.T, u string, notAfter time.Time) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	const id = "tok_doctor1"
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(7),
		Subject:      pkix.Name{CommonName: "laptop"},
		URIs:         []*url.URL{{Scheme: "sandpit", Opaque: "token:" + id}},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     notAfter,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kb, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	b, err := json.Marshal(api.TLSClientBundle{
		Format: api.TLSClientBundleFormatV1, Name: "laptop", Host: u, NotAfter: notAfter,
		CaPem: certPEM, CertPem: certPEM, KeyPem: string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb})),
		Token: api.TokenCreated{Token: api.Token{Id: id, Name: "laptop", Scope: api.TokenScopeRun}, Value: "sandpit_doctorvalue0123456789"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// For a tcp:// host, doctor checks the end date of the client certificate
// and never shows a part of the bundle.
func TestRemoteDoctorCertificate(t *testing.T) {
	const u = "tcp://192.0.2.10:7443"
	for _, tc := range []struct {
		name     string
		left     time.Duration
		code     int
		want     string
		wantWarn bool
	}{
		{"valid", 90 * 24 * time.Hour, 0, "ok    client certificate  valid until ", false},
		{"ends soon", 5*24*time.Hour + time.Hour, 0, "warn  client certificate  expires at ", true},
		// The SDK refuses an expired bundle, so the daemon check fails.
		{"expired", -time.Hour, 1, "the client certificate of the TLS bundle ", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mh := newMappedHarness(t)
			mh.mapHost(u, mh.srv)
			bundle := testBundle(t, u, time.Now().Add(tc.left))
			file := filepath.Join(t.TempDir(), "bundle.json")
			if err := os.WriteFile(file, bundle, 0o600); err != nil {
				t.Fatal(err)
			}
			mh.env[client.EnvHost] = u
			mh.env[client.EnvTLSBundle] = file
			if code := mh.run("doctor"); code != tc.code {
				t.Fatalf("exit %d\nstdout: %s\nstderr: %s", code, mh.out(), mh.errs())
			}
			if !strings.Contains(mh.out(), tc.want) {
				t.Errorf("stdout has no %q:\n%s", tc.want, mh.out())
			}
			if tc.wantWarn && !strings.Contains(mh.out(), "sandpit system tls client create") {
				t.Errorf("no hint:\n%s", mh.out())
			}
			if tc.name == "ends soon" && !strings.Contains(mh.out(), "in 5 days") {
				t.Errorf("stdout = %s", mh.out())
			}
			for _, s := range []string{"sandpit_doctorvalue", "PRIVATE KEY", "BEGIN CERTIFICATE"} {
				if strings.Contains(mh.out(), s) || strings.Contains(mh.errs(), s) {
					t.Errorf("the output has %q", s)
				}
			}
		})
	}
}

func TestCertCheck(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		left   time.Duration
		status string
		msg    string
	}{
		{30 * 24 * time.Hour, checkOK, "valid until 2027-01-19T12:00:00Z"},
		{14 * 24 * time.Hour, checkOK, "valid until 2027-01-03T12:00:00Z"},
		{14*24*time.Hour - time.Minute, checkWarn, "expires at 2027-01-03T11:59:00Z, in 13 days"},
		{36 * time.Hour, checkWarn, "expires at 2026-12-22T00:00:00Z, in 1 day"},
		{time.Hour, checkWarn, "expires at 2026-12-20T13:00:00Z, in less than 1 day"},
		{0, checkFail, "expired at 2026-12-20T12:00:00Z"},
	} {
		c := certCheck("server certificate", now.Add(tc.left), now, "hint")
		if c.Status != tc.status || c.Message != tc.msg || (c.Status != checkOK) != (c.Hint == "hint") {
			t.Errorf("%v: %+v", tc.left, c)
		}
	}
}
