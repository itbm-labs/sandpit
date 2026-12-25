//go:build e2e

package e2e

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// placeholderRE is the format of the anthropic placeholder in the guest.
var placeholderRE = regexp.MustCompile(`^sk-ant-sandpit-[A-Za-z0-9]{32}$`)

// fakeSecret returns a new value for a test secret: prefix and 32 random
// hex digits. It is not a real key.
func fakeSecret(prefix string) string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return prefix + hex.EncodeToString(b[:])
}

// setSecret runs "sandpit secret set SERVICE --value-stdin". The value is
// on stdin only, never on the command line.
func (d *Daemon) setSecret(t testing.TB, service, value string, args ...string) {
	t.Helper()
	r := d.RunWith(t, RunOptions{Stdin: strings.NewReader(value + "\n")}, append([]string{"secret", "set", service, "--value-stdin"}, args...)...)
	if r.Code != 0 {
		t.Fatalf("set the secret %s: exit code %d\n%s\n%s", service, r.Code, r.Stdout, r.Stderr)
	}
	if strings.Contains(r.Stdout+r.Stderr, value) {
		t.Errorf("secret set shows the value")
	}
}

// servePrivateAddresses returns the private addresses that the DNS of the
// test host gives for the names hosts of fakeNames, and makes the FakeNet
// serve them. Some networks give a private address for the name of a public
// service. The gateway refuses such a name before it sends anything to the
// FakeNet, unless an IP rule allows the address (see
// policy.RulePrivateAddress and allowAddresses). With the rule, the gateway
// sends CONNECT for the address on the transparent path, and the request
// must not leave the test host. With public addresses, the result is empty.
//
// Call it before the first sandbox starts: the proxy of the FakeNet reads
// its names with no lock.
func (f *FakeNet) servePrivateAddresses(t testing.TB, hosts ...string) []netip.Addr {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var out []netip.Addr
	for _, h := range hosts {
		addrs, err := net.DefaultResolver.LookupNetIP(ctx, "ip", h)
		if err != nil {
			t.Fatalf("the test host cannot resolve %s: %v. The gateway sends to the FakeNet only names that resolve on the host", h, err)
		}
		for _, a := range addrs {
			a = a.WithZone("").Unmap()
			if !policy.IsPrivate(a) || slices.Contains(out, a) {
				continue
			}
			t.Logf("the DNS of the test host gives the private address %s for %s; the FakeNet serves it", a, h)
			f.names[a.String()] = true
			out = append(out, a)
		}
	}
	return out
}

// allowAddresses adds an IP rule for port 443 of each address, as a user
// does for a service with a private address.
func (d *Daemon) allowAddresses(t testing.TB, addrs []netip.Addr) {
	t.Helper()
	for _, a := range addrs {
		d.addRule(t, "allow", "network", netip.AddrPortFrom(a, 443).String())
	}
}

// eventLog keeps the events of a daemon.
type eventLog struct {
	mu   sync.Mutex
	evs  []api.Event
	raw  []string
	done chan struct{}
}

// collectEvents reads the events of the daemon of the given types until
// the end of the test.
func collectEvents(t testing.TB, d *Daemon, types ...string) *eventLog {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stream, err := d.Client().Events(ctx, client.EventFilter{Types: types})
	if err != nil {
		cancel()
		t.Fatalf("open the event stream: %v", err)
	}
	l := &eventLog{done: make(chan struct{})}
	go func() {
		defer close(l.done)
		for {
			ev, err := stream.Next()
			if err != nil {
				return
			}
			b, _ := json.Marshal(ev)
			l.mu.Lock()
			l.evs = append(l.evs, ev)
			l.raw = append(l.raw, string(b))
			l.mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		cancel()
		stream.Close()
		<-l.done
	})
	return l
}

// events returns a copy of the events so far.
func (l *eventLog) events() ([]api.Event, []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]api.Event(nil), l.evs...), append([]string(nil), l.raw...)
}

// notDaemonFiles are the base names that a search for secret values in the
// files of the daemon leaves out: the secret store, the sandbox disks and
// the templates. A sandbox disk is a set of folders with gVisor (upper,
// work, docker, shadow and rootfs) and the file disk.img with a microVM.
var notDaemonFiles = map[string]bool{
	"secrets.json": true,
	"upper":        true, "work": true, "docker": true, "shadow": true, "rootfs": true,
	"disk.img":  true,
	"templates": true,
}

// filesWith returns the regular files under the roots that contain one of
// the values. It does not look into the folders and the files of the skip
// list (base names), and it leaves out files that it cannot read: in a
// rootless sandbox, files of guest root belong to a subordinate ID.
func filesWith(roots []string, skip map[string]bool, values ...string) []string {
	var hits []string
	for _, root := range roots {
		_ = filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if e.IsDir() {
				if p != root && skip[e.Name()] {
					return filepath.SkipDir
				}
				return nil
			}
			if !e.Type().IsRegular() || skip[e.Name()] {
				return nil
			}
			if fileHas(p, values) {
				hits = append(hits, p)
			}
			return nil
		})
	}
	return hits
}

// fileHas tells if the file p contains one of the values. It reads the
// file in parts, so a large file does not use much memory: the length of a
// sparse file can be more than the memory of the host. It returns false
// for a file that it cannot open, and it searches the part before a read
// error.
func fileHas(p string, values []string) bool {
	f, err := os.Open(p)
	if err != nil {
		return false
	}
	defer f.Close()
	// keep is the number of bytes to keep from the last part: a value can
	// start in one part and end in the next.
	keep := 0
	for _, v := range values {
		keep = max(keep, len(v)-1)
	}
	buf := make([]byte, keep+256<<10)
	n := 0
	for {
		m, err := io.ReadFull(f, buf[n:])
		n += m
		for _, v := range values {
			if bytes.Contains(buf[:n], []byte(v)) {
				return true
			}
		}
		if err != nil {
			return false
		}
		n = copy(buf, buf[n-keep:n])
	}
}

// TestFilesWith checks the search of the "no secret in logs" tests: it
// finds a value at each place of a file, it leaves out the sandbox disks,
// and its memory does not grow with the length of a file. The disk of a
// microVM is a sparse file of 64 GiB by default.
func TestFilesWith(t *testing.T) {
	const value = "sk-test-0123456789abcdef"
	const part = 256 << 10
	root := t.TempDir()
	write := func(name string, size, at int64) string {
		t.Helper()
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		f, err := os.Create(p)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := f.Truncate(size); err != nil {
			t.Fatal(err)
		}
		if at >= 0 {
			if _, err := f.WriteAt([]byte(value), at); err != nil {
				t.Fatal(err)
			}
		}
		return p
	}

	var want []string
	// The parts end near a multiple of part, so these offsets put the
	// value before, on and after each limit between two parts.
	for i := int64(-2 * int64(len(value))); i <= 2*int64(len(value)); i++ {
		want = append(want, write(fmt.Sprintf("log/%03d", i+100), 3*part, 2*part+i))
	}
	want = append(want, write("log/start", 10, 0), write("log/end", part, part-int64(len(value))))
	write("log/none", 3*part, -1)
	write("log/empty", 0, -1)
	write("sandboxes/a/disk.img", part, 100)
	write("sandboxes/b/upper/file", part, 100)
	slices.Sort(want)
	got := filesWith([]string{root}, notDaemonFiles, "not-there", value)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("filesWith found %d files, want %d:\n%v\n%v", len(got), len(want), got, want)
	}

	const size = 256 << 20
	big := write("big/file", size, size-int64(len(value)))
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	got = filesWith([]string{filepath.Dir(big)}, notDaemonFiles, value)
	runtime.ReadMemStats(&after)
	if !slices.Equal(got, []string{big}) {
		t.Errorf("filesWith found %v, want %s", got, big)
	}
	if n := after.TotalAlloc - before.TotalAlloc; n > 16<<20 {
		t.Errorf("the search of a file of %d bytes allocated %d bytes", int64(size), n)
	}
}

// headerValues returns all header values of a request as one string, for
// a search.
func headerValues(h http.Header) string {
	var b strings.Builder
	for k, vs := range h {
		for _, v := range vs {
			b.WriteString(k + ": " + v + "\n")
		}
	}
	return b.String()
}

// gunzip returns the text of a gzip body.
func gunzip(t testing.TB, body string) string {
	t.Helper()
	zr, err := gzip.NewReader(strings.NewReader(body))
	if err != nil {
		t.Fatalf("the body of %d bytes is not gzip: %v", len(body), err)
	}
	text, err := io.ReadAll(io.LimitReader(zr, 1<<20))
	if err != nil {
		t.Fatalf("read the gzip body of %d bytes: %v", len(body), err)
	}
	return string(text)
}

// TestCredentials checks the credential proxy against a fake
// api.anthropic.com (see FakeNet): injection of the real value on the
// forward and the transparent paths, removal of the real value from the
// answers, the blocks for misuse, a new value with no restart, OAuth
// tokens, and that no log, record or event has a real value.
func TestCredentials(t *testing.T) {
	d, f := netDaemon(t, nil)
	private := f.servePrivateAddresses(t, "api.github.com", "github.com")
	events := collectEvents(t, d, "alert", "network.decision")

	real1 := fakeSecret("sk-ant-api03-e2e-")
	realGH := fakeSecret("ghp_e2e")
	reals := []string{real1, realGH}
	d.setSecret(t, "anthropic", real1)
	d.setSecret(t, "github", realGH)
	ls := d.MustRun(t, "--format", "json", "secret", "ls")
	if !strings.Contains(ls.Stdout, "anthropic") || strings.Contains(ls.Stdout, real1) {
		t.Errorf("secret ls: want the name and no value:\n%s", ls.Stdout)
	}

	ws := NewWorkspace(t)
	name := UniqueName("claude")
	d.Create(t, "claude", ws, "--name", name)
	ph := strings.TrimSpace(d.Sh(t, name, `printf '%s' "$ANTHROPIC_API_KEY"`))
	if !placeholderRE.MatchString(ph) {
		t.Fatalf("ANTHROPIC_API_KEY in the guest is %q, want a placeholder sk-ant-sandpit-<32 characters>", ph)
	}
	if env := d.Sh(t, name, "env"); strings.Contains(env, real1) {
		t.Fatalf("the environment of the guest has the real secret")
	}
	// The placeholder stays the same for each command.
	if again := strings.TrimSpace(d.Sh(t, name, `printf '%s' "$ANTHROPIC_API_KEY"`)); again != ph {
		t.Errorf("the placeholder changed from %s to %s", ph, again)
	}

	// call sends a request with the placeholder to the fake API, and
	// checks the request that the server got and the answer that the
	// guest got. A path with gzip=1 gives a compressed answer, and the
	// gateway keeps the compression. It returns the server request.
	call := func(t *testing.T, path string, direct bool, current string, headers ...string) SeenRequest {
		t.Helper()
		before := len(f.RequestsTo("api.anthropic.com"))
		g := d.wantStatus(t, name, fetch{
			URL:     "https://api.anthropic.com" + path,
			Direct:  direct,
			Headers: append([]string{"x-api-key: $ANTHROPIC_API_KEY", "anthropic-version: 2023-06-01"}, headers...),
		}, http.StatusOK)
		body := g.Body
		if strings.Contains(path, "gzip=1") {
			if !strings.Contains(g.Res.Stderr, "Content-Encoding: gzip") {
				t.Errorf("the answer is not compressed:\n%s", g.Res.Stderr)
			}
			body = gunzip(t, body)
		}
		for _, v := range reals {
			if strings.Contains(g.Res.Stdout+g.Res.Stderr+body, v) {
				t.Errorf("the guest got a real secret in the answer (direct %v):\n%s", direct, g.Res)
			}
		}
		e, err := f.ParseEcho(body)
		if err != nil {
			t.Fatal(err)
		}
		if e.Path != path || !e.TLS {
			t.Errorf("the server got %s (TLS %v), want %s over TLS", e.Path, e.TLS, path)
		}
		// The server sends the value back in the body and in a header.
		// The gateway writes the placeholder in place of the real value.
		if got := strings.Join(e.Headers["X-Api-Key"], ",") + strings.Join(e.Headers["Authorization"], ","); !strings.Contains(got, ph) {
			t.Errorf("the echo of the auth header in the answer is %q, want the placeholder", got)
		}
		if !strings.Contains(g.Res.Stderr, "X-Echo-") || !strings.Contains(g.Res.Stderr, ph) {
			t.Errorf("the echo header of the answer does not have the placeholder:\n%s", g.Res.Stderr)
		}
		reqs := f.RequestsTo("api.anthropic.com")
		if len(reqs) != before+1 {
			t.Fatalf("the server got %d new requests, want 1", len(reqs)-before)
		}
		req := reqs[len(reqs)-1]
		all := headerValues(req.Header) + req.Path + req.Body
		if strings.Contains(all, ph) {
			t.Errorf("the server got the placeholder:\n%s", all)
		}
		if !strings.Contains(all, current) {
			t.Errorf("the server did not get the real value")
		}
		if req.Header.Get("Anthropic-Version") != "2023-06-01" {
			t.Errorf("the gateway changed a header that the service does not own: %q", req.Header.Get("Anthropic-Version"))
		}
		return req
	}

	t.Run("injection", func(t *testing.T) {
		// The forward proxy: BusyBox wget sends the https URL to the
		// proxy, and the gateway makes the TLS connection.
		req := call(t, "/v1/messages?path=forward", false, real1)
		if got := req.Header.Get("X-Api-Key"); got != real1 {
			t.Errorf("x-api-key at the server: got a value of %d characters, want the real value", len(got))
		}
		// The transparent path: the gateway decrypts TLS with the
		// Sandpit CA, because the host has a credential binding.
		req = call(t, "/v1/messages?path=transparent", true, real1)
		if got := req.Header.Get("X-Api-Key"); got != real1 {
			t.Errorf("x-api-key at the server: got a value of %d characters, want the real value", len(got))
		}
		// The gateway removes the value also from an answer in small
		// parts, and from a compressed answer.
		call(t, "/v1/messages?path=split&split=5", true, real1)
		call(t, "/v1/messages?path=split-forward&split=3", false, real1)
		call(t, "/v1/messages?path=gzip&gzip=1", true, real1)
		call(t, "/v1/messages?path=gzip-forward&gzip=1", false, real1)
		// The guest asks for a compressed answer.
		call(t, "/v1/messages?path=accept-gzip&gzip=1", true, real1, "Accept-Encoding: gzip")
		d.waitRecord(t, name, recordMatch{Host: "api.anthropic.com", Decision: "allow", PathType: "forward", Method: "GET", Path: "/v1/messages", Status: 200})
		d.waitRecord(t, name, recordMatch{Host: "api.anthropic.com", Decision: "allow", PathType: "intercepted", Method: "GET", Path: "/v1/messages", Status: 200})
		if res := d.checkPolicy(t, "https://api.anthropic.com/v1/messages", "--sandbox", name); res.Decision != "allow" || !res.Intercept {
			t.Errorf("policy check for the bound host: want allow and intercept: %+v", res)
		}
	})

	t.Run("github", func(t *testing.T) {
		d.allowAddresses(t, private)
		gh := strings.TrimSpace(d.Sh(t, name, `printf '%s %s' "$GH_TOKEN" "$GITHUB_TOKEN"`))
		phs := strings.Fields(gh)
		if len(phs) != 2 || !strings.HasPrefix(phs[0], "ghp_sandpit") || phs[0] == realGH {
			t.Fatalf("GH_TOKEN and GITHUB_TOKEN in the guest: %q, want placeholders ghp_sandpit<32 characters>", gh)
		}
		// The API gets a bearer token.
		g := d.wantStatus(t, name, fetch{URL: "https://api.github.com/user", Direct: true, Headers: []string{"Authorization: Bearer $GH_TOKEN"}}, http.StatusOK)
		if strings.Contains(g.Res.Stdout+g.Res.Stderr, realGH) {
			t.Errorf("the guest got the real GitHub token")
		}
		reqs := f.RequestsTo("api.github.com")
		if len(reqs) != 1 || reqs[0].Header.Get("Authorization") != "Bearer "+realGH {
			t.Errorf("api.github.com did not get the real token as a bearer token (%d requests)", len(reqs))
		}
		// Git over HTTPS gets Basic auth with the token as the password,
		// with no credential helper in the guest.
		d.wantStatus(t, name, fetch{URL: "https://github.com/e2e/repo.git/info/refs?service=git-upload-pack"}, http.StatusOK)
		reqs = f.RequestsTo("github.com")
		if len(reqs) != 1 {
			t.Fatalf("github.com got %d requests, want 1", len(reqs))
		}
		user, pass, ok := (&http.Request{Header: reqs[0].Header}).BasicAuth()
		if !ok || user != "x-access-token" || pass != realGH {
			t.Errorf("github.com did not get Basic auth with the real token (user %q, ok %v)", user, ok)
		}
	})

	t.Run("misuse", func(t *testing.T) {
		d.addRule(t, "allow", "network", "example.com", "--sandbox", name)
		// The real value, as a leak in a file of the workspace. The test
		// does not put it on a command line, so that the daemon log of
		// the exec request does not have it.
		writeFile(t, filepath.Join(ws, ".leak"), real1)
		for _, tc := range []struct {
			what string
			f    fetch
		}{
			// The placeholder to another host of the balanced preset.
			{"placeholder in a header, forward", fetch{URL: "https://api.openai.com/v1/models", Headers: []string{"x-api-key: $ANTHROPIC_API_KEY"}}},
			{"placeholder as a bearer token, forward", fetch{URL: "https://api.openai.com/v1/models", Headers: []string{"Authorization: Bearer $ANTHROPIC_API_KEY"}}},
			// Plain HTTP on the transparent path.
			{"placeholder in the query, plain HTTP", fetch{URL: "http://example.com/q?key=" + ph, Direct: true}},
			{"placeholder in the body, plain HTTP", fetch{URL: "http://example.com/upload", Direct: true, PostData: "key=$ANTHROPIC_API_KEY"}},
			// The real value to another host.
			{"real value in a header, forward", fetch{URL: "https://api.openai.com/v1/models", ShellHeader: "x-leak", Shell: "cat " + filepath.Join(ws, ".leak")}},
		} {
			g := d.Get(t, name, tc.f)
			if g.Status != http.StatusForbidden {
				t.Errorf("%s: want HTTP status 403: %s", tc.what, g)
			}
		}
		// The page of the blocked request.
		page := d.Raw(t, name, "gateway.sandpit.internal", proxyPort,
			httpRequest("GET", "https://api.openai.com/v1/models", "api.openai.com", "x-api-key: "+ph))
		checkBlockedPage(t, "misuse page", page, "builtin:credential-misuse")
		if strings.Contains(page, ph) {
			t.Errorf("the page of the blocked request has the placeholder:\n%s", page)
		}

		// With an HTTP rule, the gateway also decrypts TLS of the host on
		// the transparent path, and finds the misuse there.
		d.addRule(t, "allow", "http", "api.openai.com", "--sandbox", name)
		if g := d.Get(t, name, fetch{URL: "https://api.openai.com/v1/models", Direct: true, Headers: []string{"x-api-key: $ANTHROPIC_API_KEY"}}); g.Status != http.StatusForbidden {
			t.Errorf("placeholder in a header, intercepted: want HTTP status 403: %s", g)
		}

		// No server got a request with the placeholder or the real value.
		for _, r := range f.Requests() {
			if r.Host == "api.anthropic.com" {
				continue
			}
			if all := headerValues(r.Header) + r.Path + r.Body; strings.Contains(all, ph) || strings.Contains(all, real1) {
				t.Errorf("the server %s got a credential: %s %s", r.Host, r.Method, r.Path)
			}
		}
		if n := len(f.RequestsTo("api.openai.com")); n != 0 {
			t.Errorf("the server api.openai.com got %d requests; the gateway must block them all", n)
		}

		// The records and the alerts.
		for _, m := range []recordMatch{
			{Host: "api.openai.com", Decision: "deny", RuleID: "builtin:credential-misuse", Kind: "credential-misuse", PathType: "forward"},
			{Host: "api.openai.com", Decision: "deny", RuleID: "builtin:credential-misuse", Kind: "credential-misuse", PathType: "intercepted"},
			{Host: "example.com", Decision: "deny", RuleID: "builtin:credential-misuse", Kind: "credential-misuse", PathType: "transparent", Path: "/q"},
			{Host: "example.com", Decision: "deny", RuleID: "builtin:credential-misuse", Kind: "credential-misuse", PathType: "transparent", Path: "/upload"},
		} {
			d.waitRecord(t, name, m)
		}
		out := d.MustRun(t, "policy", "log", "--sandbox", name, "--decision", "deny").Stdout
		if !strings.Contains(out, "credential-misuse") {
			t.Errorf("the policy log table does not show the misuse:\n%s", out)
		}
		// The event stream has an alert and a network.decision event for
		// the misuse.
		Poll(t, recordTimeout, "an alert and a decision event for the misuse", func() error {
			evs, _ := events.events()
			var alert, decision bool
			for _, ev := range evs {
				if ev.Sandbox == nil || *ev.Sandbox != name {
					continue
				}
				det, _ := ev.Data["details"].(map[string]any)
				switch {
				case ev.Type == "alert" && ev.Data["kind"] == "credential-misuse" && det["service"] == "anthropic":
					alert = true
				case ev.Type == "network.decision" && ev.Data["rule_id"] == "builtin:credential-misuse" && ev.Data["kind"] == "credential-misuse":
					decision = true
				}
			}
			if !alert || !decision {
				return fmt.Errorf("alert %v, network.decision %v", alert, decision)
			}
			return nil
		})

	})

	t.Run("new value at once", func(t *testing.T) {
		real2 := fakeSecret("sk-ant-api03-e2e-new-")
		reals = append(reals, real2)
		d.setSecret(t, "anthropic", real2)
		req := call(t, "/v1/messages?path=rotated", false, real2)
		if got := req.Header.Get("X-Api-Key"); got != real2 {
			t.Errorf("x-api-key after the change of the secret: got a value of %d characters, want the new value", len(got))
		}
		req = call(t, "/v1/messages?path=rotated-transparent", true, real2)
		if got := req.Header.Get("X-Api-Key"); got != real2 {
			t.Errorf("x-api-key after the change of the secret (transparent): got a value of %d characters, want the new value", len(got))
		}
	})

	t.Run("sandbox scope", func(t *testing.T) {
		current := reals[len(reals)-1]
		realS := fakeSecret("sk-ant-api03-e2e-sandbox-")
		reals = append(reals, realS)
		d.setSecret(t, "anthropic", realS, "--sandbox", name)
		ls := d.MustRun(t, "secret", "ls").Stdout
		if row := tableRow(ls, "anthropic"); row == nil || !strings.Contains(ls, name) || strings.Contains(ls, realS) {
			t.Errorf("secret ls does not show the sandbox secret:\n%s", ls)
		}
		// A sandbox secret wins over the global secret.
		if got := call(t, "/v1/messages?path=sandbox-scope", true, realS).Header.Get("X-Api-Key"); got != realS {
			t.Errorf("x-api-key with a sandbox secret: got a value of %d characters, want the sandbox value", len(got))
		}
		d.MustRun(t, "secret", "rm", "anthropic", "--sandbox", name)
		if got := call(t, "/v1/messages?path=global-again", true, current).Header.Get("X-Api-Key"); got != current {
			t.Errorf("x-api-key after the removal of the sandbox secret: got a value of %d characters, want the global value", len(got))
		}
	})

	t.Run("import-env", func(t *testing.T) {
		realI := fakeSecret("sk-ant-api03-e2e-env-")
		reals = append(reals, realI)
		r := d.RunWith(t, RunOptions{Env: []string{"ANTHROPIC_API_KEY=" + realI}}, "secret", "import-env", "ANTHROPIC_API_KEY")
		if r.Code != 0 || strings.Contains(r.Stdout+r.Stderr, realI) {
			t.Fatalf("secret import-env: exit code %d, or the output shows the value:\n%s\n%s", r.Code, r.Stdout, r.Stderr)
		}
		if got := call(t, "/v1/messages?path=import-env", false, realI).Header.Get("X-Api-Key"); got != realI {
			t.Errorf("x-api-key after import-env: got a value of %d characters, want the value of the variable", len(got))
		}
	})

	t.Run("oauth token", func(t *testing.T) {
		token := fakeSecret("sk-ant-oat01-e2e-")
		reals = append(reals, token)
		d.setSecret(t, "anthropic", token)
		req := call(t, "/v1/messages?path=oauth", true, token)
		if got := req.Header.Get("Authorization"); got != "Bearer "+token {
			t.Errorf("Authorization at the server: got a value of %d characters, want Bearer and the token", len(got))
		}
		if got := req.Header.Get("X-Api-Key"); got != "" {
			t.Errorf("x-api-key at the server with an OAuth token: got a value of %d characters, want none", len(got))
		}
	})

	t.Run("restart keeps the placeholder", func(t *testing.T) {
		current := reals[len(reals)-1]
		d.MustRun(t, "stop", "-t", "1", name)
		d.MustRun(t, "start", name)
		if got := strings.TrimSpace(d.Sh(t, name, `printf '%s' "$ANTHROPIC_API_KEY"`)); got != ph {
			t.Errorf("the placeholder changed at the restart of the sandbox: %s, was %s", got, ph)
		}
		call(t, "/v1/messages?path=after-sandbox-restart", true, current)
		// A new daemon finds the bindings of the running sandbox again.
		d.Restart(t)
		d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)
		if got := strings.TrimSpace(d.Sh(t, name, `printf '%s' "$ANTHROPIC_API_KEY"`)); got != ph {
			t.Errorf("the placeholder changed at the restart of the daemon: %s, was %s", got, ph)
		}
		call(t, "/v1/messages?path=after-daemon-restart", false, current)
		call(t, "/v1/messages?path=after-daemon-restart-transparent", true, current)
	})

	t.Run("no secret in logs", func(t *testing.T) {
		// Records of each kind are in the log by now.
		d.waitRecord(t, name, recordMatch{Host: "api.anthropic.com", Decision: "allow", Path: "/v1/messages"})
		check := func(what, s string) {
			t.Helper()
			for i, v := range reals {
				if strings.Contains(s, v) {
					t.Errorf("%s has the real value of secret %d", what, i+1)
				}
			}
		}
		check("the daemon log", readFile(t, d.LogPath))
		check("the audit log", readFile(t, d.Paths.AuditLog()))
		check("policy log --format json", d.MustRun(t, "--format", "json", "policy", "log", "--limit", "5000").Stdout)
		check("policy log", d.MustRun(t, "policy", "log", "--limit", "5000").Stdout)
		check("sandpit inspect", d.MustRun(t, "--format", "json", "inspect", name).Stdout)
		check("secret ls", d.MustRun(t, "--format", "json", "secret", "ls").Stdout)
		_, raw := events.events()
		check("the events", strings.Join(raw, "\n"))
		// The files of the daemon: state, sandbox files, runtime files
		// and the other files of the config folder. The secret store
		// itself, the sandbox disk and the templates are left out.
		roots := []string{d.Paths.StateDir, d.Paths.DataDir, d.Paths.RuntimeDir, d.Paths.ConfigDir}
		if hits := filesWith(roots, notDaemonFiles, reals...); len(hits) > 0 {
			t.Errorf("these files of the daemon have a real secret value: %v", hits)
		}
	})
}
