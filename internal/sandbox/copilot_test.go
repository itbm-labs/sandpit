package sandbox

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/itbm-labs/sandpit/internal/templates"
)

func isCopilotWarning(w string) bool {
	return strings.HasPrefix(w, "The copilot service has no secret.")
}

// TestCopilotSecretWarning checks the warning at create for a sandbox with
// the copilot service, no copilot secret and a github secret.
func TestCopilotSecretWarning(t *testing.T) {
	te := newTestEnv(t)
	dir := filepath.Join(t.TempDir(), "layout")
	lp, err := layout.Write(dir, empty.Index)
	if err != nil {
		t.Fatal(err)
	}
	img := testImage(t, map[string]string{
		templates.LabelAgentName:     "shell",
		templates.LabelAgentServices: `["github","copilot"]`,
	}, "")
	if err := lp.AppendImage(img, layout.WithAnnotations(map[string]string{"org.opencontainers.image.ref.name": "copilot"})); err != nil {
		t.Fatal(err)
	}
	te.setSettings(func(s *config.Settings) { s.Agents["shell"] = config.Agent{Template: "oci-layout:" + dir + ":copilot"} })

	// No secret: no warning.
	sb := te.create(CreateRequest{Agent: "shell", Name: "cop1"})
	if slices.ContainsFunc(sb.Warnings, isCopilotWarning) {
		t.Errorf("no secret: warnings %q", sb.Warnings)
	}
	if !slices.ContainsFunc(sb.Creds.Bindings, func(b credentials.Binding) bool { return b.Service == "copilot" }) {
		t.Fatalf("no copilot binding: %+v", sb.Creds.Bindings)
	}

	// A github secret and no copilot secret: a warning.
	if err := te.sec.Set(secrets.ScopeGlobal, "github", []byte("ghp_REALGITHUBREALGITHUB")); err != nil {
		t.Fatal(err)
	}
	sb = te.create(CreateRequest{Agent: "shell", Name: "cop2"})
	if !slices.ContainsFunc(sb.Warnings, isCopilotWarning) {
		t.Errorf("github secret only: warnings %q", sb.Warnings)
	}
	for _, w := range sb.Warnings {
		if strings.Contains(w, "ghp_REAL") {
			t.Errorf("warning %q has the secret", w)
		}
	}

	// A copilot secret of the sandbox scope: no warning.
	if err := te.sec.Set("cop3", "copilot", []byte("github_pat_REALCOPILOT")); err != nil {
		t.Fatal(err)
	}
	sb = te.create(CreateRequest{Agent: "shell", Name: "cop3"})
	if slices.ContainsFunc(sb.Warnings, isCopilotWarning) {
		t.Errorf("copilot secret: warnings %q", sb.Warnings)
	}

	// An agent with no copilot service: no warning.
	sb = te.create(CreateRequest{Agent: "claude", Name: "cl1"})
	if slices.ContainsFunc(sb.Warnings, isCopilotWarning) {
		t.Errorf("claude: warnings %q", sb.Warnings)
	}
}

// TestCopilotSecretWarningFunc checks copilotSecretWarning with no store
// and with the secret values that the proxy does not use.
func TestCopilotSecretWarningFunc(t *testing.T) {
	svcs := []string{"github", "copilot"}
	if w := copilotSecretWarning(nil, "box", svcs); w != "" {
		t.Errorf("nil store: %q", w)
	}
	store := secrets.NewMemory()
	_ = store.Set(secrets.ScopeGlobal, "github", []byte("ghp_REALGITHUBREALGITHUB"))
	if w := copilotSecretWarning(store, "box", []string{"github"}); w != "" {
		t.Errorf("no copilot service: %q", w)
	}
	if w := copilotSecretWarning(store, "box", []string{"copilot"}); !isCopilotWarning(w) {
		t.Errorf("copilot service only: %q", w)
	}
	// A copilot secret of white space only is no secret.
	_ = store.Set(secrets.ScopeGlobal, "copilot", []byte(" \n"))
	if w := copilotSecretWarning(store, "box", svcs); !isCopilotWarning(w) {
		t.Errorf("empty copilot secret: %q", w)
	}
	// A copilot secret of another sandbox does not count.
	_ = store.Set("other", "copilot", []byte("github_pat_REALCOPILOT"))
	if w := copilotSecretWarning(store, "box", svcs); !isCopilotWarning(w) {
		t.Errorf("copilot secret of another sandbox: %q", w)
	}
	_ = store.Set("box", "copilot", []byte("github_pat_REALCOPILOT"))
	if w := copilotSecretWarning(store, "box", svcs); w != "" {
		t.Errorf("copilot secret: %q", w)
	}
	// A github secret of another sandbox does not count.
	store = secrets.NewMemory()
	_ = store.Set("other", "github", []byte("ghp_REALGITHUBREALGITHUB"))
	if w := copilotSecretWarning(store, "box", svcs); w != "" {
		t.Errorf("github secret of another sandbox: %q", w)
	}
}
