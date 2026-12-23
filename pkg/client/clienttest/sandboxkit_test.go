package clienttest

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// wantStatus checks that err is a *client.Error with this HTTP status.
func wantStatus(t *testing.T, what string, err error, status int) {
	t.Helper()
	var ce *client.Error
	if !errors.As(err, &ce) || ce.Status != status {
		t.Errorf("%s: error %v, want HTTP %d", what, err, status)
	}
}

func TestCreateWithKits(t *testing.T) {
	c, _ := newStubClient(t)
	ctx := context.Background()
	op, err := c.CreateSandbox(ctx, api.SandboxCreate{
		Agent: "shell",
		Name:  ptr("box"),
		Kits: &[]api.KitRefArgs{
			{Ref: "acme/kit:1", Args: &map[string]string{"token": "a-private-value"}},
			{Ref: "docker.io/acme/mixin:2"},
		},
		RejectCapabilities: &[]string{"ssh-agent@1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	done, err := c.Wait(ctx, op.Id)
	if err != nil {
		t.Fatal(err)
	}
	if done.Sandbox == nil || done.Sandbox.Kit == nil || !slices.Equal(done.Sandbox.Kit.Refs, []string{"docker.io/acme/kit:1", "docker.io/acme/mixin:2"}) {
		t.Fatalf("sandbox %+v", done.Sandbox)
	}
	k, err := c.SandboxKit(ctx, "box")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(k)
	if strings.Contains(string(raw), "a-private-value") {
		t.Errorf("the kit state shows an argument value: %s", raw)
	}
	if len(k.Refs) != 2 || k.Refs[0].Args == nil || (*k.Refs[0].Args)["token"] != redactedValue || deref(k.Phase) != "runtime" {
		t.Errorf("kit %s", raw)
	}
	if !strings.Contains(k.Lock, `"reference":"docker.io/acme/kit:1"`) {
		t.Errorf("lock %s", k.Lock)
	}
	// The kit of the sandbox is in use.
	if list, err := c.ListSandboxes(ctx, nil); err != nil || len(list) != 1 {
		t.Fatalf("list %v %v", list, err)
	}

	// Bad requests add no sandbox.
	for name, req := range map[string]api.SandboxCreate{
		"template":  {Agent: "shell", Template: ptr("alpine:3"), Kits: &[]api.KitRefArgs{{Ref: "acme/kit:1"}}},
		"folder":    {Agent: "shell", Kits: &[]api.KitRefArgs{{Ref: "./kit"}}},
		"twice":     {Agent: "shell", Kits: &[]api.KitRefArgs{{Ref: "acme/kit:1"}, {Ref: "docker.io/acme/kit:1"}}},
		"no ref":    {Agent: "shell", Kits: &[]api.KitRefArgs{{Ref: " "}}},
		"reject":    {Agent: "shell", RejectCapabilities: &[]string{"ssh-agent@1"}},
		"options":   {Agent: "shell", KitOptions: &api.KitOptions{OpenUrlIsolated: ptr(true)}},
		"long arg":  {Agent: "shell", Kits: &[]api.KitRefArgs{{Ref: "acme/kit:1", Args: &map[string]string{"a": strings.Repeat("v", maxKitArgValue+1)}}}},
		"many kits": {Agent: "shell", Kits: func() *[]api.KitRefArgs { l := make([]api.KitRefArgs, maxSandboxKits+1); return &l }()},
	} {
		_, err := c.CreateSandbox(ctx, req)
		wantStatus(t, name, err, http.StatusBadRequest)
	}
	if list, err := c.ListSandboxes(ctx, nil); err != nil || len(list) != 1 {
		t.Errorf("a refused create added a sandbox: %v, %v", list, err)
	}
	// An empty kit list is not a request with kits.
	op, err = c.CreateSandbox(ctx, api.SandboxCreate{Agent: "codex", Kits: &[]api.KitRefArgs{}})
	if err != nil {
		t.Fatalf("create with an empty kit list: %v", err)
	}
	done, err = c.Wait(ctx, op.Id)
	if err != nil {
		t.Fatal(err)
	}
	if done.Sandbox.Kit != nil {
		t.Errorf("an empty kit list gave a kit summary %+v", done.Sandbox.Kit)
	}
	_, err = c.SandboxKit(ctx, done.Sandbox.Name)
	wantStatus(t, "sandbox with no kits", err, http.StatusNotFound)
	_, err = c.SandboxKit(ctx, "nobody")
	wantStatus(t, "no sandbox", err, http.StatusNotFound)
}

func TestRecreateSandboxFake(t *testing.T) {
	c, _ := newStubClient(t)
	ctx := context.Background()
	op, err := c.CreateSandbox(ctx, api.SandboxCreate{Agent: "shell", Name: ptr("box"), Start: ptr(false), Kits: &[]api.KitRefArgs{{Ref: "acme/kit:1"}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Wait(ctx, op.Id); err != nil {
		t.Fatal(err)
	}
	// The same kits.
	op, err = c.RecreateSandbox(ctx, "box", api.SandboxRecreate{})
	if err != nil {
		t.Fatal(err)
	}
	if op.Kind != api.OperationKindSandboxRecreate {
		t.Errorf("operation kind %s", op.Kind)
	}
	if _, err := c.Wait(ctx, op.Id); err != nil {
		t.Fatal(err)
	}
	// New kits.
	op, err = c.RecreateSandbox(ctx, "box", api.SandboxRecreate{Kits: &[]api.KitRefArgs{{Ref: "acme/kit:2", Args: &map[string]string{"a": "b"}}}})
	if err != nil {
		t.Fatal(err)
	}
	done, err := c.Wait(ctx, op.Id)
	if err != nil {
		t.Fatal(err)
	}
	if done.Sandbox == nil || done.Sandbox.Kit == nil || !slices.Equal(done.Sandbox.Kit.Refs, []string{"docker.io/acme/kit:2"}) || done.Sandbox.Kit.Phase != nil {
		t.Errorf("sandbox %+v", done.Sandbox)
	}
	k, err := c.SandboxKit(ctx, "box")
	if err != nil {
		t.Fatal(err)
	}
	if len(k.Refs) != 1 || k.Refs[0].Ref != "docker.io/acme/kit:2" || k.Phase != nil {
		t.Errorf("kit %+v", k)
	}
	// Errors.
	_, err = c.RecreateSandbox(ctx, "box", api.SandboxRecreate{Kits: &[]api.KitRefArgs{}})
	wantStatus(t, "empty kits", err, http.StatusBadRequest)
	_, err = c.RecreateSandbox(ctx, "nobody", api.SandboxRecreate{})
	wantStatus(t, "no sandbox", err, http.StatusNotFound)
	op, err = c.CreateSandbox(ctx, api.SandboxCreate{Agent: "codex", Name: ptr("plain")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Wait(ctx, op.Id); err != nil {
		t.Fatal(err)
	}
	_, err = c.RecreateSandbox(ctx, "plain", api.SandboxRecreate{})
	wantStatus(t, "sandbox with no kits", err, http.StatusConflict)
}

func TestSystemInfoKits(t *testing.T) {
	c, _ := newStubClient(t)
	info, err := c.SystemInfo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if info.KitCapabilities == nil || len(*info.KitCapabilities) != 0 || deref(info.KitSpecVersion) != kits.SpecVersion {
		t.Errorf("kit fields %v %v", info.KitCapabilities, info.KitSpecVersion)
	}
}
