package cli

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

func TestParseEnvLines(t *testing.T) {
	got, err := parseEnvLines([]byte("\xef\xbb\xbf# a comment\n\n  A=1\nB=x = y \r\nC\nD=\nE=\"q\"\n\t# more\nF=a#b\nA=2"))
	if err != nil {
		t.Fatal(err)
	}
	want := []envEntry{
		{3, "A", "1", true}, {4, "B", "x = y ", true}, {5, "C", "", false}, {6, "D", "", true},
		{7, "E", `"q"`, true}, {9, "F", "a#b", true}, {10, "A", "2", true},
	}
	if len(got) != len(want) {
		t.Fatalf("%+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("entry %d: %+v, want %+v", i, got[i], want[i])
		}
	}
	for _, tt := range []struct{ text, want string }{
		{"A=1\n=secret", "line 2 has no variable name"},
		{"export A=secret", "line 1 starts with export"},
		{"A B=secret", "line 1 has a space"},
		{"hunter2 secret", "line 1 has a space"},
		{"A=\xff", "not UTF-8"},
		{"A=\x00secret", "NUL byte"},
	} {
		_, err := parseEnvLines([]byte(tt.text))
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%q: %v, want %q", tt.text, err, tt.want)
		}
		if err != nil && strings.Contains(err.Error(), "secret") {
			t.Errorf("%q: the error has a part of the file: %v", tt.text, err)
		}
	}
}

func FuzzParseEnvLines(f *testing.F) {
	f.Add([]byte("A=1\nB\n# c\n"))
	f.Add([]byte("export A=1\r\n = \n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		list, err := parseEnvLines(data)
		if err != nil {
			if strings.ContainsAny(err.Error(), "\n\x1b") {
				t.Fatalf("the error is not safe for a terminal: %q", err)
			}
			return
		}
		last := 0
		for _, e := range list {
			if !validEnvKey(e.name) || strings.ContainsAny(e.value, "\n\x00") || e.line <= last || !e.set && e.value != "" {
				t.Fatalf("entry %+v", e)
			}
			last = e.line
		}
	})
}

// createdEnv returns the environment of the last create request.
func createdEnv(t *testing.T, h *harness) map[string]string {
	t.Helper()
	reqs := h.srv.RequestsTo("POST", "/v1/sandboxes")
	if len(reqs) == 0 {
		t.Fatal("no create request")
	}
	var req api.SandboxCreate
	if err := json.Unmarshal(reqs[len(reqs)-1].Body, &req); err != nil {
		t.Fatal(err)
	}
	if req.Env == nil {
		return nil
	}
	return *req.Env
}

func TestCreateEnvOptions(t *testing.T) {
	h := newHarness(t)
	h.env["FROM_HOST"], h.env["FILE_HOST"] = "host value", "file host"
	file := filepath.Join(t.TempDir(), "app.env")
	if err := os.WriteFile(file, []byte("# settings\nMODE=dev\nQUOTED=\"x\"\nFILE_HOST\nFILE_UNSET\nWINS=file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.mustRun(0, "create", "shell", h.workspace("app"), "--env-file", file, "-e", "FROM_HOST", "-e", "UNSET", "-e", "WINS=flag", "-e", "EMPTY=", "-e", "EQ=a=b")
	want := map[string]string{"MODE": "dev", "QUOTED": `"x"`, "FILE_HOST": "file host", "FROM_HOST": "host value", "WINS": "flag", "EMPTY": "", "EQ": "a=b"}
	if got := createdEnv(t, h); !maps.Equal(got, want) {
		t.Errorf("env %v, want %v", got, want)
	}
	for _, w := range []string{
		"-e UNSET: the variable is not set on this computer",
		"line 5 of " + file + ": the variable FILE_UNSET is not set",
		"line 3 of " + file + ": the value of QUOTED has quotes",
	} {
		if !strings.Contains(h.errs(), w) {
			t.Errorf("stderr = %q, want %q", h.errs(), w)
		}
	}
	if strings.Contains(h.errs(), "host value") {
		t.Errorf("a value is in the output: %q", h.errs())
	}

	n := len(h.srv.Requests)
	h.mustRun(125, "create", "shell", h.workspace("two"), "-e", "=secret")
	h.mustRun(125, "create", "shell", h.workspace("two"), "--env-file", file+".nope")
	if !strings.Contains(h.errs(), "Error: cannot read the env file "+file+".nope: "+syscall.ENOENT.Error()) {
		t.Errorf("stderr = %q", h.errs())
	}
	if len(h.srv.Requests) != n {
		t.Error("a bad option sent a request")
	}
}

// TestEnvCredentials checks that no value of a credential goes from this
// computer into a sandbox by its variable name.
func TestEnvCredentials(t *testing.T) {
	h := newHarness(t)
	h.env["ANTHROPIC_API_KEY"], h.env["STRIPE_KEY"], h.env["OTHER_KEY"] = "sk-real", "sk-stripe", "sk-other"
	h.srv.Lock()
	h.srv.Secrets["global/stripe"] = api.Secret{Scope: "global", Name: "stripe", Kind: api.SecretKindCustom, Env: &[]string{"STRIPE_KEY"}}
	h.srv.Secrets["box/other"] = api.Secret{Scope: "box", Name: "other", Kind: api.SecretKindCustom, Env: &[]string{"OTHER_KEY"}}
	h.srv.Unlock()
	file := filepath.Join(t.TempDir(), "app.env")
	if err := os.WriteFile(file, []byte("A=1\nANTHROPIC_API_KEY=sk-real\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ws := h.workspace("app")
	for _, tt := range []struct {
		args []string
		want string
	}{
		{[]string{"create", "shell", ws, "-e", "ANTHROPIC_API_KEY"}, "ANTHROPIC_API_KEY (from the environment of this computer) is a variable of the credential service anthropic"},
		{[]string{"run", "shell", ws, "--env-file", file}, "ANTHROPIC_API_KEY (from line 2 of " + file + ") is a variable of the credential service anthropic"},
		{[]string{"create", "shell", ws, "-e", "STRIPE_KEY"}, "is a variable of the custom secret stripe"},
		{[]string{"create", "shell", ws, "--name", "box", "-e", "OTHER_KEY"}, "is a variable of the custom secret other"},
	} {
		h.mustRun(125, tt.args...)
		if !strings.Contains(h.errs(), tt.want) || strings.Contains(h.errs(), "sk-") {
			t.Errorf("%q: stderr = %q, want %q", tt.args, h.errs(), tt.want)
		}
	}
	if n := len(h.srv.RequestsTo("POST", "/v1/sandboxes")); n != 0 {
		t.Fatalf("%d create requests", n)
	}
	// A secret of another sandbox does not count, and a value that the user
	// types is a decision of the user.
	h.mustRun(0, "create", "shell", ws, "-e", "OTHER_KEY", "-e", "ANTHROPIC_API_KEY=typed", "--env-file", file)
	if got := createdEnv(t, h); got["OTHER_KEY"] != "sk-other" || got["ANTHROPIC_API_KEY"] != "typed" {
		t.Errorf("env %v", got)
	}

	// exec has the same rule.
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "shell"})
	h.mustRun(125, "exec", "-e", "OTHER_KEY", "box", "--", "true")
	if !strings.Contains(h.errs(), "is a variable of the custom secret other") {
		t.Errorf("stderr = %q", h.errs())
	}
	h.env["PLAIN"] = "p"
	h.mustRun(0, "exec", "-d", "-e", "PLAIN", "--env-file", os.DevNull, "box", "--", "true")
	reqs := h.srv.RequestsTo("POST", "/v1/sandboxes/box/exec")
	if len(reqs) != 1 || !strings.Contains(string(reqs[0].Body), `"PLAIN":"p"`) {
		t.Fatalf("exec requests %+v", reqs)
	}
}
