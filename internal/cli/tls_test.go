//go:build !windows

package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// TestTLSClientCreate checks that tls client create writes the bundle to a
// new file with the mode 0600, and never writes over a file.
func TestTLSClientCreate(t *testing.T) {
	rh := newRemoteHarness(t, "cli")
	rh.fake.startTLS(t)
	rh.env["SANDPIT_HOST"] = rh.fake.host()

	rh.mustRun(0, "system", "tls", "client", "create", "laptop", "--scope", "run", "--root", "/srv/work", "--expires", "30d")
	file := filepath.Join(rh.wd, "sandpit-tls-laptop.json")
	fi, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("bundle mode %o", fi.Mode().Perm())
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	b, err := client.ParseTLSBundle(data)
	if err != nil {
		t.Fatalf("the bundle file is not valid: %v", err)
	}
	if strings.Contains(rh.out()+rh.errs(), b.Token.Value) || strings.Contains(rh.out()+rh.errs(), "PRIVATE KEY") {
		t.Error("the output has the token or the key")
	}
	if !strings.Contains(rh.out(), "Wrote the client bundle "+file+" (mode 0600)") || !strings.Contains(rh.errs(), "sandpit host add HOST --bundle sandpit-tls-laptop.json") {
		t.Errorf("output %q %q", rh.out(), rh.errs())
	}
	reqs := rh.fake.requests("POST", "/v1/system/remote/tls-clients")
	var req api.TLSClientCreate
	if len(reqs) != 1 || json.Unmarshal(reqs[0].Body, &req) != nil || req.Scope != api.TokenScopeRun || *req.ExpiresIn != 30*86400 || strs(req.Roots)[0] != "/srv/work" {
		t.Fatalf("requests %+v", reqs)
	}

	// The file exists: no new token on the daemon.
	if code := rh.run("system", "tls", "client", "create", "laptop", "--scope", "run"); code != 125 || !strings.Contains(rh.errs(), "exists") {
		t.Errorf("file exists: exit %d\n%s", code, rh.errs())
	}
	if n := len(rh.fake.requests("POST", "/v1/system/remote/tls-clients")); n != 1 {
		t.Errorf("%d requests after a refused create", n)
	}
	// An API error removes the new file.
	rh.fake.mu.Lock()
	ca := rh.fake.ca
	rh.fake.ca = nil
	rh.fake.mu.Unlock()
	if code := rh.run("system", "tls", "client", "create", "other", "--scope", "run"); code != 125 {
		t.Errorf("API error: exit %d\n%s", code, rh.errs())
	}
	if _, err := os.Stat(filepath.Join(rh.wd, "sandpit-tls-other.json")); !os.IsNotExist(err) {
		t.Errorf("the file of a failed create stays: %v", err)
	}
	rh.fake.mu.Lock()
	rh.fake.ca = ca
	rh.fake.mu.Unlock()

	// -o - writes the bundle to stdout, but not to a terminal. JSON gives
	// a summary with no key.
	rh.term.isTerm = true
	if code := rh.run("system", "tls", "client", "create", "ci", "--scope", "read", "-o", "-"); code != 125 || !strings.Contains(rh.errs(), "does not write it to a terminal") {
		t.Errorf("-o - in a terminal: exit %d\n%s", code, rh.errs())
	}
	rh.term.isTerm = false
	rh.mustRun(0, "system", "tls", "client", "create", "ci", "--scope", "read", "-o", "-")
	if _, err := client.ParseTLSBundle([]byte(rh.out())); err != nil {
		t.Errorf("-o -: %v", err)
	}
	rh.mustRun(0, "--format", "json", "system", "tls", "client", "create", "ci2", "--scope", "read", "-o", "ci2.json")
	var sum bundleSummary
	if err := json.Unmarshal([]byte(rh.out()), &sum); err != nil || sum.File != filepath.Join(rh.wd, "ci2.json") || sum.Token.Name != "ci2" || strings.Contains(rh.out(), "sandpit_") || strings.Contains(rh.out(), "KEY") {
		t.Errorf("JSON summary: %v\n%s", err, rh.out())
	}
	if code := rh.run("system", "tls", "client", "create", "x", "--scope", "read", "--root", "/a"); code != 125 || !strings.Contains(rh.errs(), "only a run token") {
		t.Errorf("roots for read: exit %d\n%s", code, rh.errs())
	}
}

// TestTLSInfo checks system tls info.
func TestTLSInfo(t *testing.T) {
	rh := newRemoteHarness(t, "cli")
	rh.env["SANDPIT_HOST"] = rh.fake.host()
	rh.mustRun(0, "system", "tls", "info")
	if !strings.Contains(rh.out(), "Remote socket (SSH):") || !strings.Contains(rh.out(), "on at "+rh.fake.dir) || !strings.Contains(rh.out(), "TLS listener:") || !strings.Contains(rh.out(), "off") {
		t.Errorf("tls info (off):\n%s", rh.out())
	}
	if strings.Contains(rh.out(), "HTTP listener:") {
		t.Errorf("tls info of an older daemon:\n%s", rh.out())
	}
	rh.fake.startTLS(t)
	rh.fake.mu.Lock()
	rh.fake.remote.Http = &api.RemoteHTTPAccess{}
	rh.fake.mu.Unlock()
	rh.mustRun(0, "system", "tls", "info")
	if !strings.Contains(rh.out(), "off (set remote.http.listen; if it is set, sandpit doctor tells more)") {
		t.Errorf("tls info with no HTTP listener:\n%s", rh.out())
	}
	rh.fake.mu.Lock()
	rh.fake.remote.Http = &api.RemoteHTTPAccess{Enabled: true, Listen: ptr("127.0.0.1:7780")}
	rh.fake.mu.Unlock()
	rh.mustRun(0, "system", "tls", "info")
	if !strings.Contains(rh.out(), "on at 127.0.0.1:7780") {
		t.Errorf("tls info with an HTTP listener:\n%s", rh.out())
	}
	if !strings.Contains(rh.out(), "on at 127.0.0.1:") || !strings.Contains(rh.out(), "CA SHA-256:") || !strings.Contains(rh.out(), rh.fake.ca.sha256()) || !strings.Contains(rh.out(), "TLS names:") ||
		!strings.Contains(rh.out(), "Server SHA-256:") || rh.fake.serverSHA256 == "" || !strings.Contains(rh.out(), rh.fake.serverSHA256) {
		t.Errorf("tls info (on):\n%s", rh.out())
	}
	rh.mustRun(0, "--format", "json", "system", "tls", "info")
	var ra api.RemoteAccess
	if err := json.Unmarshal([]byte(rh.out()), &ra); err != nil || !ra.Tls.Enabled || !ra.Ssh.Enabled {
		t.Errorf("tls info JSON: %v\n%s", err, rh.out())
	}
}

// TestTLSHost checks a tcp:// host end to end: host add --bundle checks the
// bundle with the TLS listener and keeps it in the keychain, and --host
// NAME then uses the client certificate and the token of the bundle.
func TestTLSHost(t *testing.T) {
	rh := newRemoteHarness(t, "cli")
	rh.fake.startTLS(t)
	rh.env["SANDPIT_HOST"] = rh.fake.host()
	rh.mustRun(0, "system", "tls", "client", "create", "laptop", "--scope", "run")
	file := filepath.Join(rh.wd, "sandpit-tls-laptop.json")

	// A file that other users can read.
	if err := os.Chmod(file, 0o644); err != nil {
		t.Fatal(err)
	}
	if code := rh.run("host", "add", "lab", "--bundle", file); code != 125 || !strings.Contains(rh.errs(), "mode 0644") || !strings.Contains(rh.errs(), "Hint: Run: chmod 600 "+file) {
		t.Errorf("mode 0644: exit %d\n%s", code, rh.errs())
	}
	if err := os.Chmod(file, 0o600); err != nil {
		t.Fatal(err)
	}
	rh.mustRun(0, "host", "add", "lab", "--bundle", "sandpit-tls-laptop.json")
	if !strings.Contains(rh.out(), "Saved host lab: "+rh.fake.tlsHost+" (access run over tls") || !strings.Contains(rh.out(), "Delete the file") {
		t.Errorf("host add --bundle:\n%s", rh.out())
	}
	h, err := rh.store().Get("lab")
	if err != nil || h.TLS == "" || h.Token != "" || h.Scope != "run" || h.TokenName != "laptop" {
		t.Fatalf("saved host %+v %v", h, err)
	}
	if reqs := rh.fake.requests("GET", "/v1/system/info"); len(reqs) == 0 || !reqs[len(reqs)-1].TLS || reqs[len(reqs)-1].Token == "" {
		t.Errorf("the check did not use TLS and the token: %+v", reqs)
	}

	// The saved host works with no bundle file.
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	rh.env["SANDPIT_HOST"] = ""
	rh.mustRun(0, "--host", "lab", "system", "info")
	if !strings.Contains(rh.out(), "Access:") || !strings.Contains(rh.out(), "run over tls (token laptop)") {
		t.Errorf("--host lab:\n%s", rh.out())
	}
	rh.mustRun(0, "host", "ls")
	if !strings.Contains(rh.out(), "tls") {
		t.Errorf("host ls:\n%s", rh.out())
	}

	// --bundle - reads stdin, and SANDPIT_TLS_BUNDLE works with a tcp://
	// URL.
	rh.env["SANDPIT_HOST"] = rh.fake.host()
	rh.mustRun(0, "system", "tls", "client", "create", "ci", "--scope", "read", "-o", "ci.json")
	data, err := os.ReadFile(filepath.Join(rh.wd, "ci.json"))
	if err != nil {
		t.Fatal(err)
	}
	rh.stdin = strings.NewReader(string(data))
	rh.mustRun(0, "host", "add", "lab2", "--bundle", "-")
	if strings.Contains(rh.out(), "Delete the file") {
		t.Errorf("host add --bundle -: %s", rh.out())
	}
	rh.env["SANDPIT_HOST"] = rh.fake.tlsHost
	rh.env[client.EnvTLSBundle] = filepath.Join(rh.wd, "ci.json")
	rh.mustRun(0, "system", "info")
	if !strings.Contains(rh.out(), "read over tls") {
		t.Errorf("SANDPIT_TLS_BUNDLE:\n%s", rh.out())
	}
	delete(rh.env, client.EnvTLSBundle)

	// A bundle for a tcp:// host cannot go with an ssh:// URL, and a bad
	// bundle gives an error with no key in it.
	if code := rh.run("host", "add", "lab3", "ssh://me@lab", "--bundle", filepath.Join(rh.wd, "ci.json")); code != 125 || !strings.Contains(rh.errs(), "only for a tcp:// daemon") {
		t.Errorf("ssh URL with a bundle: exit %d\n%s", code, rh.errs())
	}
	bad := filepath.Join(rh.wd, "bad.json")
	if err := os.WriteFile(bad, []byte(`{"format":"sandpit-tls-client/1","key_pem":"-----BEGIN PRIVATE KEY-----secret"`), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := rh.run("host", "add", "lab3", "--bundle", bad); code != 125 || strings.Contains(rh.errs(), "secret") {
		t.Errorf("bad bundle: exit %d\n%s", code, rh.errs())
	}
	if err := os.WriteFile(bad, make([]byte, client.MaxTLSBundleSize+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := rh.run("host", "add", "lab3", "--bundle", bad); code != 125 || !strings.Contains(rh.errs(), "larger than 65536 bytes") {
		t.Errorf("big bundle: exit %d\n%s", code, rh.errs())
	}
}
