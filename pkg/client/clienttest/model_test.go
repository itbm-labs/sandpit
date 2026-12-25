package clienttest

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

func TestModelServer(t *testing.T) {
	c, srv := newStubClient(t)
	srv.Models = map[string][]api.ModelInfo{"ollama": {{Name: "coder", ContextWindow: ptr(8192)}}}
	ctx := context.Background()
	server := func(provider, name string) *api.ModelServer {
		m := &api.ModelServer{Provider: &provider}
		if name != "" {
			m.Name = &name
		}
		return m
	}
	got, err := c.CheckModel(ctx, api.ModelCheck{Agent: "claude", Model: server("ollama", "")})
	if err != nil || got.Model == nil || deref(got.Model.Name) != "coder" || deref(got.Model.BaseUrl) != "http://localhost:11434" || len(deref(got.Models)) != 1 {
		t.Errorf("check %+v, %v", got, err)
	}
	if got, err := c.CheckModel(ctx, api.ModelCheck{Agent: "claude"}); err != nil || got.Model != nil {
		t.Errorf("check with no server %+v, %v", got, err)
	}
	if got, err := c.CheckModel(ctx, api.ModelCheck{Agent: "claude", Model: server("ollama", "x"), ListOnly: ptr(true)}); err != nil || len(deref(got.Models)) != 1 {
		t.Errorf("list %+v, %v", got, err)
	}
	for _, tc := range []struct {
		agent string
		model *api.ModelServer
		code  string
	}{
		{"claude", server("lmstudio", "coder"), "unavailable"},
		{"claude", server("ollama", "other"), "invalid_argument"},
		{"claude", server("x", ""), "invalid_argument"},
		{"shell", server("ollama", ""), "invalid_argument"},
		{"claude", &api.ModelServer{Name: ptr("coder")}, "invalid_argument"},
	} {
		_, cerr := c.CheckModel(ctx, api.ModelCheck{Agent: tc.agent, Model: tc.model})
		_, serr := c.CreateSandbox(ctx, api.SandboxCreate{Agent: tc.agent, Model: tc.model})
		for what, err := range map[string]error{"check": cerr, "create": serr} {
			var e *client.Error
			if !errors.As(err, &e) || e.Code != tc.code {
				t.Errorf("%s %+v: %v, want %s", what, tc.model, err, tc.code)
			}
		}
	}

	op, err := c.CreateSandbox(ctx, api.SandboxCreate{Agent: "claude", Name: ptr("box"), Model: server("ollama", ""), Ask: ptr(true)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Wait(ctx, op.Id); err != nil {
		t.Fatal(err)
	}
	if sb, err := c.GetSandbox(ctx, "box"); err != nil || sb.Model == nil || deref(sb.Model.Name) != "coder" || !deref(sb.Ask) {
		t.Errorf("sandbox %+v, %v", sb, err)
	}

	// A sandbox that exists.
	for _, tc := range []struct {
		req  api.SandboxCreate
		code string
	}{
		{api.SandboxCreate{Model: server("ollama", "coder")}, ""},
		{api.SandboxCreate{Model: server("none", "")}, "conflict"},
		{api.SandboxCreate{Ask: ptr(false)}, "conflict"},
		{api.SandboxCreate{Ask: ptr(true)}, ""},
	} {
		tc.req.Agent, tc.req.Name = "claude", ptr("box")
		_, err := c.CreateSandbox(ctx, tc.req)
		var e *client.Error
		if (err != nil) != (tc.code != "") || errors.As(err, &e) && e.Code != tc.code {
			t.Errorf("%+v: %v, want %q", tc.req, err, tc.code)
		}
	}

	// An older daemon.
	srv.Lock()
	srv.NoModels = true
	srv.Unlock()
	var e *client.Error
	if _, err := c.CheckModel(ctx, api.ModelCheck{Agent: "claude"}); !errors.As(err, &e) || e.Status != http.StatusNotFound {
		t.Errorf("check of an older daemon: %v", err)
	}
	if _, err := c.CreateSandbox(ctx, api.SandboxCreate{Agent: "claude", Ask: ptr(true)}); !errors.As(err, &e) || e.Status != http.StatusBadRequest {
		t.Errorf("create of an older daemon: %v", err)
	}
}
