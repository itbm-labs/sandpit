package daemon

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/tokens"
)

func TestLoadDaemonID(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	path := filepath.Join(t.TempDir(), "data", "daemon-id")

	// A missing file gets a new ID with mode 0600.
	id, err := loadDaemonID(path, log)
	if err != nil {
		t.Fatal(err)
	}
	if len(id) != daemonIDDigits || strings.Trim(id, "0123456789abcdef") != "" {
		t.Fatalf("ID %q is not 32 hexadecimal digits", id)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, want 0600", fi.Mode().Perm())
	}

	// The ID stays the same at the next start.
	again, err := loadDaemonID(path, log)
	if err != nil || again != id {
		t.Fatalf("second load = %q, %v; want %q", again, err, id)
	}

	// A file that is not valid gets a new ID.
	for _, bad := range []string{"", "short", strings.Repeat("G", daemonIDDigits), strings.Repeat("a", 200)} {
		if err := os.WriteFile(path, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := loadDaemonID(path, log)
		if err != nil {
			t.Fatalf("load with %q: %v", bad, err)
		}
		if got == id || len(got) != daemonIDDigits {
			t.Errorf("load with %q = %q; want a new ID", bad, got)
		}
		if read, err := readDaemonID(path); err != nil || read != got {
			t.Errorf("file after load with %q = %q, %v; want %q", bad, read, err, got)
		}
	}

	// A link in place of the file is not followed.
	if runtime.GOOS != "windows" {
		target := filepath.Join(t.TempDir(), "elsewhere")
		if err := os.WriteFile(target, []byte(id+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
		got, err := loadDaemonID(path, log)
		if err != nil || got == id {
			t.Errorf("load with a link = %q, %v; want a new ID", got, err)
		}
		if data, _ := os.ReadFile(target); string(data) != id+"\n" {
			t.Errorf("the target of the link changed: %q", data)
		}
	}
}

// TestRunTokens checks the token store and the daemon ID of a running
// daemon: the local socket needs no token, a token works on it, and the
// token file never holds a token value.
func TestRunTokens(t *testing.T) {
	useFileSecrets(t)
	p := testPaths(t)
	stop := startDaemon(t, p)
	c := unixClient(p.Socket())

	do := func(method, path, token string, body any) (int, []byte) {
		t.Helper()
		var rd io.Reader
		if body != nil {
			b, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			rd = bytes.NewReader(b)
		}
		req, err := http.NewRequest(method, "http://sandpitd"+path, rd)
		if err != nil {
			t.Fatal(err)
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		out, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, out
	}

	type clientAccess struct {
		Scope     string `json:"scope"`
		Transport string `json:"transport"`
		TokenName string `json:"token_name"`
	}
	type systemInfo struct {
		DaemonID string       `json:"daemon_id"`
		Client   clientAccess `json:"client"`
	}
	status, body := do("GET", "/v1/system/info", "", nil)
	var info systemInfo
	if err := json.Unmarshal(body, &info); err != nil || status != http.StatusOK {
		t.Fatalf("info %d %v", status, err)
	}
	fileID, err := readDaemonID(p.DaemonIDFile())
	if err != nil || info.DaemonID != fileID {
		t.Errorf("daemon_id %q, file %q (%v)", info.DaemonID, fileID, err)
	}
	if info.Client != (clientAccess{Scope: "admin", Transport: "local"}) {
		t.Errorf("client %+v, want the admin scope on the local socket", info.Client)
	}

	status, body = do("POST", "/v1/tokens", "", map[string]any{"name": "laptop", "scope": "read"})
	var created struct {
		Value string `json:"value"`
		Token struct {
			ID string `json:"id"`
		} `json:"token"`
	}
	if err := json.Unmarshal(body, &created); err != nil || status != http.StatusCreated || created.Value == "" {
		t.Fatalf("create %d %v", status, err)
	}
	secret := created.Value[len(tokens.Prefix)+tokens.IDLength+1:]
	status, body = do("GET", "/v1/system/info", created.Value, nil)
	info = systemInfo{}
	if err := json.Unmarshal(body, &info); err != nil || status != http.StatusOK ||
		info.Client != (clientAccess{Scope: "read", Transport: "local", TokenName: "laptop"}) {
		t.Errorf("info with the token: %d %+v %v", status, info.Client, err)
	}
	if status, _ := do("POST", "/v1/tokens", created.Value, map[string]any{"name": "x", "scope": "read"}); status != http.StatusForbidden {
		t.Errorf("create with a read token: status %d, want 403", status)
	}
	if status, _ := do("GET", "/v1/system/info", created.Value[:len(created.Value)-10]+"AAAAAAAAAA", nil); status != http.StatusUnauthorized {
		t.Errorf("info with a wrong token: status %d, want 401", status)
	}

	// The token file has mode 0600 and no token value.
	data, err := os.ReadFile(p.TokensFile())
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte(created.Value)) || bytes.Contains(data, []byte(secret)) {
		t.Error("the token file holds the token value")
	}
	if fi, err := os.Stat(p.TokensFile()); err != nil || runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Errorf("token file %v, %v", fi, err)
	}

	if status, _ := do("DELETE", "/v1/tokens/"+created.Token.ID, "", nil); status != http.StatusNoContent {
		t.Errorf("revoke: status %d", status)
	}
	if status, _ := do("GET", "/v1/system/info", created.Value, nil); status != http.StatusUnauthorized {
		t.Errorf("info with a revoked token: status %d, want 401", status)
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}

	// The daemon log never has the token value.
	log, err := os.ReadFile(p.DaemonLog())
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(log, []byte(secret)) {
		t.Error("the daemon log holds the secret part of a token")
	}
}
