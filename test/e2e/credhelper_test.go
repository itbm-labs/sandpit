//go:build e2e

package e2e

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// fakeCredHelperScript is the credential helper e2e: a shell script. The
// test replaces @KEY@, @VALUE@ and @FAIL@. The helper gives the content of
// the file @VALUE@ for the key @KEY@, and exits with 2 (no value) for
// another key. While the file @FAIL@ exists, it exits with 3 (log in
// needed).
const fakeCredHelperScript = `#!/bin/sh
case "$1" in
get)
	in=$(cat)
	if [ -e '@FAIL@' ]; then exit 3; fi
	case "$in" in
	*'"@KEY@"'*) printf '{"version":1,"value":"%s"}\n' "$(cat '@VALUE@')" ;;
	*) exit 2 ;;
	esac ;;
list)
	cat >/dev/null
	printf '{"version":1,"keys":[{"key":"@KEY@","description":"The e2e key"}]}\n' ;;
version)
	printf '{"version":1,"name":"e2e","helper_version":"1.0"}\n' ;;
*) exit 4 ;;
esac
`

// fakeCredHelper is the helper e2e of a daemon.
type fakeCredHelper struct {
	key, valueFile, failFile string
}

// newFakeCredHelper puts the helper e2e in the default folder of the
// helpers of d. The folder and the program belong to the user of the test,
// which is also the user of the daemon.
func newFakeCredHelper(t *testing.T, d *Daemon) *fakeCredHelper {
	t.Helper()
	var b [8]byte
	_, _ = rand.Read(b[:])
	dir := t.TempDir()
	h := &fakeCredHelper{
		key:       "e2e/anthropic-" + hex.EncodeToString(b[:]),
		valueFile: filepath.Join(dir, "value"),
		failFile:  filepath.Join(dir, "fail"),
	}
	script := strings.NewReplacer("@KEY@", h.key, "@VALUE@", h.valueFile, "@FAIL@", h.failFile).Replace(fakeCredHelperScript)
	helpers := d.Paths.CredentialHelpersDir()
	if err := os.MkdirAll(helpers, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(helpers, "sandpit-credential-e2e"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return h
}

// setValue changes the value that the helper gives.
func (h *fakeCredHelper) setValue(t *testing.T, v string) {
	t.Helper()
	if err := os.WriteFile(h.valueFile, []byte(v), 0o600); err != nil {
		t.Fatal(err)
	}
}

// setFail makes the helper fail, or work again.
func (h *fakeCredHelper) setFail(t *testing.T, fail bool) {
	t.Helper()
	if !fail {
		if err := os.Remove(h.failFile); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		return
	}
	if err := os.WriteFile(h.failFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

// secretOf returns the secret scope/name of "sandpit secret ls", or nil.
func secretOf(t *testing.T, d *Daemon, scope, name string) *api.Secret {
	t.Helper()
	r := d.MustRun(t, "--format", "json", "secret", "ls")
	var list []api.Secret
	if err := json.Unmarshal([]byte(r.Stdout), &list); err != nil {
		t.Fatalf("secret ls: %v\n%s", err, r.Stdout)
	}
	for i := range list {
		if list[i].Scope == scope && list[i].Name == name {
			return &list[i]
		}
	}
	return nil
}

func TestCredentialHelper(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake credential helper is a shell script")
	}
	// With no cache, the daemon runs the helper for each value.
	d, f := netDaemon(t, map[string]any{"credential_helpers": map[string]any{"cache_ttl": "0s"}})
	events := collectEvents(t, d, "alert")
	h := newFakeCredHelper(t, d)
	value1 := fakeSecret("sk-ant-api03-helper-")
	value2 := fakeSecret("sk-ant-api03-helper-")
	value3 := fakeSecret("sk-ant-api03-helper-")
	values := []string{value1, value2, value3}
	h.setValue(t, value1)

	// The daemon finds the helper and runs its verbs.
	r := d.MustRun(t, "secret", "helpers", "ls")
	if !strings.Contains(r.Stdout, "e2e") || !strings.Contains(r.Stdout, "1.0") || !strings.Contains(r.Stdout, "sandpit-credential-e2e") {
		t.Fatalf("secret helpers ls:\n%s", r.Stdout)
	}
	r = d.MustRun(t, "secret", "helpers", "keys", "e2e")
	if !strings.Contains(r.Stdout, h.key) || !strings.Contains(r.Stdout, "The e2e key") {
		t.Fatalf("secret helpers keys:\n%s", r.Stdout)
	}

	// The secret gets its value from the helper. The daemon keeps no
	// value for it.
	d.MustRun(t, "secret", "set", "anthropic", "--helper", "e2e", "--key", h.key)
	sec := secretOf(t, d, "global", "anthropic")
	if sec == nil || sec.Helper == nil || *sec.Helper != "e2e" || str(sec.Store) != "helper:e2e" {
		t.Fatalf("secret ls: %+v", sec)
	}
	// A value write over a helper secret fails.
	r = d.RunWith(t, RunOptions{Stdin: strings.NewReader(fakeSecret("sk-ant-api03-other-") + "\n")}, "secret", "set", "anthropic", "--value-stdin")
	if r.Code == 0 || !strings.Contains(r.Stderr, "credential helper e2e") {
		t.Fatalf("value write over a helper secret: exit %d\n%s", r.Code, r.Stderr)
	}

	ws := NewWorkspace(t)
	name := UniqueName("claude")
	d.Create(t, "claude", ws, "--name", name)
	ph := strings.TrimSpace(d.Sh(t, name, `printf '%s' "$ANTHROPIC_API_KEY"`))
	if !placeholderRE.MatchString(ph) {
		t.Fatalf("ANTHROPIC_API_KEY in the guest is %q, want a placeholder", ph)
	}

	// call sends a request with the placeholder, and checks that the
	// server got want.
	call := func(t *testing.T, want string) {
		t.Helper()
		before := len(f.RequestsTo("api.anthropic.com"))
		g := d.wantStatus(t, name, fetch{
			URL:     "https://api.anthropic.com/v1/messages",
			Headers: []string{"x-api-key: $ANTHROPIC_API_KEY", "anthropic-version: 2023-06-01"},
		}, http.StatusOK)
		for _, v := range values {
			if strings.Contains(g.Res.Stdout+g.Res.Stderr, v) {
				t.Errorf("the guest got a value of the helper")
			}
		}
		reqs := f.RequestsTo("api.anthropic.com")
		if len(reqs) != before+1 {
			t.Fatalf("the server got %d new requests, want 1", len(reqs)-before)
		}
		if got := reqs[len(reqs)-1].Header.Get("X-Api-Key"); got != want {
			t.Errorf("x-api-key at the server: got a value of %d characters, want the value of the helper", len(got))
		}
	}

	t.Run("injection", func(t *testing.T) {
		call(t, value1)
		// With no cache, a new value has an effect at once.
		h.setValue(t, value2)
		call(t, value2)
	})

	t.Run("cache", func(t *testing.T) {
		d.MustRun(t, "secret", "set", "anthropic", "--helper", "e2e", "--key", h.key, "--cache", "1h")
		call(t, value2)
		// The daemon keeps the value for the cache time.
		h.setValue(t, value3)
		call(t, value2)
		// A new reference drops the value from the cache.
		d.MustRun(t, "secret", "set", "anthropic", "--helper", "e2e", "--key", h.key, "--cache", "0")
		call(t, value3)
	})

	t.Run("failure", func(t *testing.T) {
		h.setFail(t, true)
		// The gateway does not send the request, and the daemon sends an
		// alert.
		before := len(f.RequestsTo("api.anthropic.com"))
		g := d.Get(t, name, fetch{URL: "https://api.anthropic.com/v1/messages", Headers: []string{"x-api-key: $ANTHROPIC_API_KEY"}})
		if g.Status != http.StatusBadGateway {
			t.Errorf("a request while the helper fails: want HTTP status %d: %s", http.StatusBadGateway, g)
		}
		if n := len(f.RequestsTo("api.anthropic.com")) - before; n != 0 {
			t.Errorf("the server got %d requests while the helper fails, want 0", n)
		}
		if strings.Contains(g.Res.Stdout+g.Res.Stderr, h.key) {
			t.Errorf("the guest got the key of the helper")
		}
		Poll(t, 30*time.Second, "an alert credential-helper", func() error {
			_, raw := events.events()
			for _, e := range raw {
				if strings.Contains(e, `"credential-helper"`) {
					if !strings.Contains(e, "e2e") || strings.Contains(e, h.key) {
						return fmt.Errorf("the alert does not name the helper, or has the key: %s", e)
					}
					return nil
				}
			}
			return fmt.Errorf("no alert in %d events", len(raw))
		})
		h.setFail(t, false)
	})

	t.Run("command", func(t *testing.T) {
		// The helper exec runs a command of the settings.
		prog := filepath.Join(t.TempDir(), "get-token")
		if err := os.WriteFile(prog, []byte("#!/bin/sh\nexec cat \"$1\"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		d.MustRun(t, "settings", "set", "credential_helpers.commands.e2e-token", "--", prog, h.valueFile)
		h.setValue(t, value1+"\n")
		d.MustRun(t, "secret", "set", "anthropic", "--helper", "exec", "--key", "e2e-token")
		call(t, value1)
		if r := d.Run(t, "secret", "set", "anthropic", "--helper", "exec", "--key", "typo"); r.Code == 0 || !strings.Contains(r.Stderr, "credential_helpers.commands") {
			t.Errorf("a key with no command: exit %d\n%s", r.Code, r.Stderr)
		}
		h.setValue(t, value3)
		d.MustRun(t, "secret", "set", "anthropic", "--helper", "e2e", "--key", h.key)
	})

	t.Run("restart", func(t *testing.T) {
		d.Restart(t)
		sec := secretOf(t, d, "global", "anthropic")
		if sec == nil || str(sec.Store) != "helper:e2e" {
			t.Fatalf("after a restart: %+v", sec)
		}
	})

	t.Run("remove", func(t *testing.T) {
		// The removal runs no helper, so it works also while the helper
		// fails.
		h.setFail(t, true)
		d.MustRun(t, "secret", "rm", "anthropic")
		h.setFail(t, false)
		if sec := secretOf(t, d, "global", "anthropic"); sec != nil {
			t.Fatalf("after rm: %+v", sec)
		}
		// The secret takes a value again.
		d.setSecret(t, "anthropic", value1)
		if sec := secretOf(t, d, "global", "anthropic"); sec == nil || sec.Helper != nil {
			t.Fatalf("after a new value: %+v", sec)
		}
	})

	// No log and no event has the key or a value of the helper. The log
	// has all starts of the daemon.
	_, raw := events.events()
	all := d.logTail(0) + strings.Join(raw, "\n")
	if strings.Contains(all, h.key) {
		t.Errorf("the daemon log or an event has the key of the helper")
	}
	for _, v := range values {
		if strings.Contains(all, v) {
			t.Errorf("the daemon log or an event has a value of the helper")
		}
	}
}
