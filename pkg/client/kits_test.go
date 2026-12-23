package client

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// testOp returns a pending operation of the kind k.
func testOp(k api.OperationKind) api.Operation {
	return api.Operation{Id: "op-1", Kind: k, State: api.OperationStatePending, CreatedAt: time.Unix(1700000000, 0).UTC()}
}

// checkOp returns a check that the answer is the operation op-1 of the
// kind k.
func checkOp(k api.OperationKind) func(t *testing.T, v any) {
	return func(t *testing.T, v any) {
		t.Helper()
		op := decodeAs[api.Operation](t, v)
		if op.Id != "op-1" || op.Kind != k {
			t.Errorf("operation %+v, want op-1 of the kind %s", op, k)
		}
	}
}

// TestKitShapes checks the requests of the kit, grant, host mount and
// volume calls, and how they read the answers.
func TestKitShapes(t *testing.T) {
	now := time.Unix(1700000000, 0).UTC()
	kit := api.Kit{Id: "sha256:abc", Ref: "docker.io/acme/kit:1", Digest: "sha256:abc", Kind: api.KitKindMixin, Capabilities: []string{"network"}, PulledAt: now}
	refs := []api.KitRefArgs{{Ref: "docker.io/acme/kit:1", Args: &map[string]string{"version": "3"}}}
	grant := api.KitGrant{Id: "g1", Identity: "sha256:abc", ApprovedAt: now, Surface: map[string]any{}}
	runShapes(t, []shapeCase{
		{
			name: "ListKits", method: http.MethodGet, path: "/v1/kits",
			call:   func(ctx context.Context, c *Client) (any, error) { return c.ListKits(ctx) },
			status: http.StatusOK, answer: api.KitList{Items: []api.Kit{kit}},
			check: func(t *testing.T, v any) {
				if got := v.([]api.Kit); len(got) != 1 || got[0].Ref != kit.Ref {
					t.Errorf("kits %+v", got)
				}
			},
		},
		{
			name: "PullKit", method: http.MethodPost, path: "/v1/kits/pull", key: true,
			contentType: "application/json", body: `{"ref":"docker.io/acme/kit:1"}`,
			call:   func(ctx context.Context, c *Client) (any, error) { return c.PullKit(ctx, "docker.io/acme/kit:1") },
			status: http.StatusAccepted, answer: testOp(api.OperationKindKitPull),
			check: checkOp(api.OperationKindKitPull),
		},
		{
			name: "InspectKit", method: http.MethodPost, path: "/v1/kits/inspect", key: true,
			body: `{"kits":[{"ref":"docker.io/acme/kit:1","args":{"version":"3"}}],"reject_capabilities":["host-mount"]}`,
			call: func(ctx context.Context, c *Client) (any, error) {
				return c.InspectKit(ctx, api.KitInspectRequest{Kits: refs, RejectCapabilities: &[]string{"host-mount"}})
			},
			status: http.StatusOK,
			answer: map[string]any{"capabilities": []any{}, "kits": []any{kit}, "surface": map[string]any{"network": true}, "widenings": []any{}},
			check: func(t *testing.T, v any) {
				in := decodeAs[api.KitInspection](t, v)
				if len(in.Kits) != 1 || in.Surface["network"] != true {
					t.Errorf("inspection %+v", in)
				}
			},
		},
		{
			name: "RemoveKit", method: http.MethodDelete, path: "/v1/kits/sha256:abc",
			call:   func(ctx context.Context, c *Client) (any, error) { return nil, c.RemoveKit(ctx, "sha256:abc") },
			status: http.StatusNoContent,
		},
		{
			name: "ListKitGrants", method: http.MethodGet, path: "/v1/kits/grants",
			call:   func(ctx context.Context, c *Client) (any, error) { return c.ListKitGrants(ctx) },
			status: http.StatusOK, answer: map[string]any{"items": []any{grant}},
			check: func(t *testing.T, v any) {
				if got := v.([]api.KitGrant); len(got) != 1 || got[0].Id != "g1" {
					t.Errorf("grants %+v", got)
				}
			},
		},
		{
			name: "PutKitGrant", method: http.MethodPut, path: "/v1/kits/grants", key: true,
			body: `{"kits":[{"ref":"docker.io/acme/kit:1","args":{"version":"3"}}],"accept":["network"]}`,
			call: func(ctx context.Context, c *Client) (any, error) {
				return c.PutKitGrant(ctx, api.KitGrantRequest{Kits: refs, Accept: &[]string{"network"}})
			},
			status: http.StatusOK, answer: grant,
			check: func(t *testing.T, v any) {
				if g := decodeAs[api.KitGrant](t, v); g.Identity != "sha256:abc" {
					t.Errorf("grant %+v", g)
				}
			},
		},
		{
			name: "DeleteKitGrant", method: http.MethodDelete, path: "/v1/kits/grants/g1",
			call:   func(ctx context.Context, c *Client) (any, error) { return nil, c.DeleteKitGrant(ctx, "g1") },
			status: http.StatusNoContent,
		},
		{
			name: "ListHostMounts", method: http.MethodGet, path: "/v1/kits/host-mounts", query: "ref=docker.io%2Facme%2Fkit%3A1",
			call: func(ctx context.Context, c *Client) (any, error) {
				return c.ListHostMounts(ctx, &api.ListHostMountsParams{Ref: ptr("docker.io/acme/kit:1")})
			},
			status: http.StatusOK,
			answer: map[string]any{"items": []any{api.HostMount{Id: "m1", Identity: "sha256:abc", HostPath: "/home/u/.cache/kit", Path: "/cache"}}},
			check: func(t *testing.T, v any) {
				if got := v.([]api.HostMount); len(got) != 1 || got[0].Id != "m1" {
					t.Errorf("host mounts %+v", got)
				}
			},
		},
		{
			name: "ListHostMounts/nil", method: http.MethodGet, path: "/v1/kits/host-mounts",
			call:   func(ctx context.Context, c *Client) (any, error) { return c.ListHostMounts(ctx, nil) },
			status: http.StatusOK, answer: map[string]any{"items": []any{}},
		},
		{
			name: "RemoveHostMount", method: http.MethodDelete, path: "/v1/kits/host-mounts/m1",
			call:   func(ctx context.Context, c *Client) (any, error) { return nil, c.RemoveHostMount(ctx, "m1") },
			status: http.StatusNoContent,
		},
		{
			name: "ListVolumes", method: http.MethodGet, path: "/v1/volumes", query: "sandbox=sb1&name=cache",
			call: func(ctx context.Context, c *Client) (any, error) {
				return c.ListVolumes(ctx, &api.ListVolumesParams{Sandbox: ptr("sb1"), Name: ptr("cache")})
			},
			status: http.StatusOK,
			answer: map[string]any{"items": []any{api.Volume{Name: "cache", Sandbox: "sb1", Path: "/cache", Storage: api.VolumeStorageBlock}}},
			check: func(t *testing.T, v any) {
				if got := v.([]api.Volume); len(got) != 1 || got[0].Name != "cache" {
					t.Errorf("volumes %+v", got)
				}
			},
		},
		{
			name: "RemoveVolume", method: http.MethodDelete, path: "/v1/volumes/cache", query: "sandbox=sb1",
			call: func(ctx context.Context, c *Client) (any, error) {
				return nil, c.RemoveVolume(ctx, "cache", &api.RemoveVolumeParams{Sandbox: ptr("sb1")})
			},
			status: http.StatusNoContent,
		},
		{
			name: "RemoveVolume/nil", method: http.MethodDelete, path: "/v1/volumes/cache",
			call:   func(ctx context.Context, c *Client) (any, error) { return nil, c.RemoveVolume(ctx, "cache", nil) },
			status: http.StatusNoContent,
		},
		{
			name: "SandboxKit", method: http.MethodGet, path: "/v1/sandboxes/sb1/kit",
			call:   func(ctx context.Context, c *Client) (any, error) { return c.SandboxKit(ctx, "sb1") },
			status: http.StatusOK, answer: api.SandboxKit{Lock: "sha256:def", Refs: refs},
			check: func(t *testing.T, v any) {
				if k := decodeAs[api.SandboxKit](t, v); k.Lock != "sha256:def" || len(k.Refs) != 1 {
					t.Errorf("sandbox kit %+v", k)
				}
			},
		},
		{
			name: "RecreateSandbox", method: http.MethodPost, path: "/v1/sandboxes/sb1/recreate", key: true,
			body: `{"kits":[{"ref":"docker.io/acme/kit:1","args":{"version":"3"}}]}`,
			call: func(ctx context.Context, c *Client) (any, error) {
				return c.RecreateSandbox(ctx, "sb1", api.SandboxRecreate{Kits: &refs})
			},
			status: http.StatusAccepted, answer: testOp(api.OperationKindSandboxRecreate),
			check: checkOp(api.OperationKindSandboxRecreate),
		},
	})
}

// TestKitErrors checks that a kit error keeps its code and reason.
func TestKitErrors(t *testing.T) {
	c, _ := newShapeClient(t, func(w http.ResponseWriter, _ *http.Request) {
		writeTestJSON(w, http.StatusUnprocessableEntity, api.Error{Code: CodeInvalid, Message: "the kit is not valid", Reason: ptr(ReasonKitInvalid)})
	})
	_, err := c.PullKit(context.Background(), "docker.io/acme/kit:1")
	var e *Error
	if !errors.As(err, &e) || e.Code != CodeInvalid || e.Reason != ReasonKitInvalid || e.Status != http.StatusUnprocessableEntity {
		t.Fatalf("error %#v, want invalid with the reason %s", err, ReasonKitInvalid)
	}
}
