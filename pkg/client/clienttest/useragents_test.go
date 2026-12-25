package clienttest

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

func TestUserAgents(t *testing.T) {
	c, srv := newStubClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	names := func() []string {
		t.Helper()
		list, err := c.ListAgents(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, a := range list {
			if a.Definition != nil {
				t.Errorf("the list has the file of %s", a.Name)
			}
			out = append(out, a.Name)
		}
		return out
	}
	if got := names(); !slices.Contains(got, "claude") || !slices.Contains(got, "shell") || !slices.IsSorted(got) {
		t.Errorf("agents of a new fake: %q", got)
	}

	const text = "version: 1\nname: mine\nimage: acme/mine:1\ncommand: [mine]\npermission_flags: [--yes]\nservices: [openai]\n"
	a, err := c.AddAgent(ctx, api.AgentAdd{Definition: text, Origin: ptr("mine.yaml")})
	if err != nil {
		t.Fatal(err)
	}
	if a.Name != "mine" || a.Source != api.AgentSourceUser || *a.Definition != text || *a.Template != "acme/mine:1" || !slices.Equal(*a.Command, []string{"mine", "--yes"}) {
		t.Errorf("AddAgent = %+v", a)
	}
	if got := srv.AgentFiles(); len(got) != 1 || *got["mine"].Origin != "mine.yaml" {
		t.Errorf("files %+v", got)
	}
	_, err = c.AddAgent(ctx, api.AgentAdd{Definition: text})
	wantKitLibErr(t, err, http.StatusConflict, "conflict", "")
	if _, err = c.AddAgent(ctx, api.AgentAdd{Definition: text, Replace: ptr(true)}); err != nil {
		t.Error(err)
	}
	_, err = c.AddAgent(ctx, api.AgentAdd{Definition: "version: 1\nname: mine\n"})
	wantKitLibErr(t, err, http.StatusBadRequest, "invalid_argument", "")
	if got := names(); !slices.Contains(got, "mine") {
		t.Errorf("agents %q", got)
	}

	srv.AddAgentFile("version: 1\nname: claude\npermission_flags: []\n")
	if a, err = c.Agent(ctx, "claude"); err != nil || a.Overrides == nil || !*a.Overrides || *a.Extends != "claude" {
		t.Errorf("Agent = %+v, %v", a, err)
	}
	_, err = c.Agent(ctx, "nosuch")
	wantKitLibErr(t, err, http.StatusNotFound, "not_found", "")

	if err := c.RemoveAgent(ctx, "claude"); err != nil {
		t.Error(err)
	}
	if a, err = c.Agent(ctx, "claude"); err != nil || a.Source != api.AgentSourceBuiltin {
		t.Errorf("Agent = %+v, %v", a, err)
	}
	wantKitLibErr(t, c.RemoveAgent(ctx, "claude"), http.StatusNotFound, "not_found", "")

	srv.SetNoAgents()
	if _, err = c.ListAgents(ctx, false); err == nil {
		t.Error("no error from a daemon with no agent endpoints")
	}
}
