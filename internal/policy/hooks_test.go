package policy

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// writeScript writes an executable shell script.
func writeScript(t *testing.T, body string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell scripts need a Unix host")
	}
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("no /bin/sh")
	}
	path := filepath.Join(t.TempDir(), "hook")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestExecHook(t *testing.T) {
	t.Setenv("SANDPIT_TEST_SECRET", "sk-very-secret")
	dir := t.TempDir()
	in := filepath.Join(dir, "in.json")
	env := filepath.Join(dir, "env.txt")
	allow := writeScript(t, "cat > "+in+"\nenv > "+env+"\necho '{\"decision\":\"allow\",\"reason\":\"company \\u0001rule\"}'\n")
	req := Request{Sandbox: "box", Host: "git.corp.example", IP: ip("8.8.8.8"), Port: 443, Method: "GET", Path: "/a?token=x", Phase: PhaseHTTP}

	h := NewExecHook(allow, 0)
	if h.Name() != "hook" {
		t.Errorf("Name() = %q", h.Name())
	}
	a, err := h.Decide(context.Background(), req)
	if err != nil || a != Allow {
		t.Fatalf("Decide = %q, %v", a, err)
	}
	var got HookInput
	if err := json.Unmarshal([]byte(readFile(t, in)), &got); err != nil {
		t.Fatal(err)
	}
	want := HookInput{Sandbox: "box", Host: "git.corp.example", IP: "8.8.8.8", Port: 443, Method: "GET", Path: "/a"}
	if got != want {
		t.Errorf("hook input %+v, want %+v", got, want)
	}
	if strings.Contains(readFile(t, env), "sk-very-secret") {
		t.Error("the hook got a secret from the environment of the daemon")
	}
	if !strings.Contains(readFile(t, env), "SANDPIT_HOOK=decision") {
		t.Error("no SANDPIT_HOOK variable")
	}

	// The reason goes into the decision, with no control characters.
	e := newTestEngine(t, "default: deny-all\n", Options{Hooks: []DecisionHook{h}})
	d := e.Decide(context.Background(), conn("box", "x.example", 443))
	if d.Action != Allow || d.RuleID != "hook:hook" || !strings.Contains(d.Reason, "company ?rule") {
		t.Errorf("decision %+v", d)
	}

	tests := []struct {
		name, body string
		want       Action
		wantErr    bool
	}{
		{"deny", "echo '{\"decision\":\"deny\"}'", Deny, false},
		{"abstain", "echo '{\"decision\":\"\"}'", "", false},
		{"bad decision", "echo '{\"decision\":\"ask\"}'", "", true},
		{"bad json", "echo 'allow'", "", true},
		{"no output", "true", "", true},
		{"exit code", "echo '{\"decision\":\"allow\"}'; exit 3", "", true},
		{"too much output", "yes '{\"decision\":\"allow\"}' | head -c 200000", "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := NewExecHook(writeScript(t, tt.body), 0)
			a, err := h.Decide(context.Background(), req)
			if a != tt.want || (err != nil) != tt.wantErr {
				t.Errorf("Decide = %q, %v; want %q, error %v", a, err, tt.want, tt.wantErr)
			}
		})
	}

	t.Run("timeout", func(t *testing.T) {
		h := NewExecHook(writeScript(t, "sleep 5\necho '{\"decision\":\"allow\"}'"), 100*time.Millisecond)
		start := time.Now()
		a, err := h.Decide(context.Background(), req)
		if a != "" || err == nil {
			t.Errorf("Decide = %q, %v; want abstain", a, err)
		}
		if d := time.Since(start); d > 3*time.Second {
			t.Errorf("the timeout took %v", d)
		}
	})
	t.Run("missing", func(t *testing.T) {
		h := NewExecHook(filepath.Join(t.TempDir(), "none"), 0)
		if a, err := h.Decide(context.Background(), req); a != "" || err == nil {
			t.Errorf("Decide = %q, %v", a, err)
		}
	})
}

func TestHTTPHook(t *testing.T) {
	var gotIn HookInput
	var gotType string
	mux := http.NewServeMux()
	mux.HandleFunc("/allow", func(w http.ResponseWriter, r *http.Request) {
		gotType = r.Header.Get("Content-Type")
		if r.Method != http.MethodPost {
			http.Error(w, "method", http.StatusMethodNotAllowed)
			return
		}
		body, _ := io.ReadAll(r.Body)
		json.Unmarshal(body, &gotIn) //nolint:errcheck // The test checks gotIn.
		w.Write([]byte(`{"decision":"allow","reason":"ok"}`))
	})
	mux.HandleFunc("/deny", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"decision":"deny"}`)) })
	mux.HandleFunc("/abstain", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{}`)) })
	mux.HandleFunc("/error", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"decision":"allow"}`, http.StatusInternalServerError)
	})
	mux.HandleFunc("/redirect", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/allow", http.StatusTemporaryRedirect)
	})
	mux.HandleFunc("/slow", func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body) //nolint:errcheck // Read the body, so that the server sees the client go.
		select {
		case <-time.After(5 * time.Second):
		case <-r.Context().Done():
		}
		w.Write([]byte(`{"decision":"allow"}`))
	})
	mux.HandleFunc("/big", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"decision":"allow","reason":"` + strings.Repeat("x", 100000) + `"}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	req := Request{Sandbox: "box", Host: "a.example", Port: 443}
	h := NewHTTPHook(srv.URL+"/allow?token=secret", 0)
	if strings.Contains(h.Name(), "secret") || !strings.HasPrefix(h.Name(), "127.0.0.1:") {
		t.Errorf("Name() = %q", h.Name())
	}
	if a, err := h.Decide(context.Background(), req); a != Allow || err != nil {
		t.Fatalf("allow: %q, %v", a, err)
	}
	if gotIn.Host != "a.example" || gotIn.Sandbox != "box" || gotIn.Port != 443 || gotType != "application/json" {
		t.Errorf("input %+v, type %q", gotIn, gotType)
	}
	tests := []struct {
		path    string
		want    Action
		wantErr bool
	}{
		{"/deny", Deny, false},
		{"/abstain", "", false},
		{"/error", "", true},
		{"/redirect", "", true},
		{"/big", "", true},
		{"/missing", "", true},
	}
	for _, tt := range tests {
		h := NewHTTPHook(srv.URL+tt.path, 0)
		a, err := h.Decide(context.Background(), req)
		if a != tt.want || (err != nil) != tt.wantErr {
			t.Errorf("%s: %q, %v; want %q, error %v", tt.path, a, err, tt.want, tt.wantErr)
		}
	}
	start := time.Now()
	if a, err := NewHTTPHook(srv.URL+"/slow", 100*time.Millisecond).Decide(context.Background(), req); a != "" || err == nil {
		t.Errorf("slow: %q, %v", a, err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("the timeout took %v", d)
	}
	if a, err := NewHTTPHook("://bad", 0).Decide(context.Background(), req); a != "" || err == nil {
		t.Errorf("bad URL: %q, %v", a, err)
	}
}
