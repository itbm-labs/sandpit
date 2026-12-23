package server

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// serveUnix serves the handler of h on a Unix socket and returns an SDK
// client for it.
func serveUnix(t *testing.T, h *harness) *client.Client {
	t.Helper()
	dir, err := os.MkdirTemp("", "sp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "api.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h.srv.handler(), ReadHeaderTimeout: 10 * time.Second}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	c, err := client.New("unix://"+sock, client.WithPollInterval(5*time.Millisecond, 20*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestSDKClient(t *testing.T) {
	h, _, execID := attachHarness(t)
	c := serveUnix(t, h)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	if hl, err := c.Health(ctx); err != nil || hl.Status != "ok" {
		t.Fatalf("health %v, %v", hl, err)
	}

	// Errors become typed SDK errors.
	if _, err := c.GetSandbox(ctx, "nope"); !client.IsNotFound(err) {
		t.Errorf("get unknown sandbox: %v", err)
	}
	if err := c.UnpublishPort(ctx, "box", 8080); !client.IsNotFound(err) {
		t.Errorf("unpublish with no port: %v", err)
	}

	// Ports: publish, list, and remove by host address and by host port.
	if p, err := c.PublishPort(ctx, "box", api.Port{HostPort: 8080, GuestPort: 3000}); err != nil || p.HostIp == nil || *p.HostIp != "127.0.0.1" {
		t.Fatalf("publish %+v, %v", p, err)
	}
	if _, err := c.PublishPort(ctx, "box", api.Port{HostIp: ptr("::1"), HostPort: 8080, GuestPort: 3000}); err != nil {
		t.Fatalf("publish ::1: %v", err)
	}
	if _, err := c.PublishPort(ctx, "box", api.Port{HostPort: 8080, GuestPort: 4000}); !client.IsConflict(err) {
		t.Errorf("publish conflict: %v", err)
	}
	if _, err := c.PublishPort(ctx, "nope", api.Port{HostPort: 8080, GuestPort: 3000}); !client.IsNotFound(err) {
		t.Errorf("publish to an unknown sandbox: %v", err)
	}
	if ports, err := c.ListPorts(ctx, "box"); err != nil || len(ports) != 2 {
		t.Fatalf("list %+v, %v", ports, err)
	}
	if err := c.UnpublishPortAddr(ctx, "box", "::1", 8080); err != nil {
		t.Fatalf("unpublish ::1: %v", err)
	}
	if err := c.UnpublishPortAddr(ctx, "box", "::1", 8080); !client.IsNotFound(err) {
		t.Errorf("unpublish ::1 again: %v", err)
	}
	if err := c.UnpublishPort(ctx, "box", 8080); err != nil {
		t.Fatalf("unpublish: %v", err)
	}
	if ports, err := c.ListPorts(ctx, "box"); err != nil || len(ports) != 0 {
		t.Fatalf("list after unpublish %+v, %v", ports, err)
	}

	// Create with the SDK, which sends an Idempotency-Key.
	op, err := c.CreateSandbox(ctx, api.SandboxCreate{Agent: "shell"})
	if err != nil || op.Kind != "sandbox.create" {
		t.Fatalf("create %+v, %v", op, err)
	}

	// Attach: echo, then exit code 3 at close-stdin.
	var out bytes.Buffer
	sess, err := c.Attach(ctx, execID, client.AttachOptions{Stdin: strings.NewReader("ping"), Stdout: &out, CloseStdin: true})
	if err != nil {
		t.Fatal(err)
	}
	code, err := sess.Wait()
	if err != nil || code != 3 {
		t.Errorf("attach: code %d, %v", code, err)
	}
	if out.String() != "ping" {
		t.Errorf("output %q", out.String())
	}

	// Files.
	data := makeTar(t, map[string]string{"f.txt": "content"})
	if err := c.CopyTo(ctx, "box", "/w", bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	h.mgr.files["/w/f.txt"] = data
	rc, err := c.CopyFrom(ctx, "box", "/w/f.txt", false)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(rc)
	rc.Close()
	if !bytes.Equal(got, data) {
		t.Error("CopyFrom gave other bytes")
	}
	if hdr, err := c.Stat(ctx, "box", "/w/f.txt", false); err != nil || hdr.Name != "f.txt" {
		t.Errorf("stat %v, %v", hdr, err)
	}

	// Events with replay.
	first := h.bus.Publish(events.Event{Type: events.TypeAlert, Sandbox: "box", Data: events.Alert{Kind: "a", Message: "1"}})
	h.bus.Publish(events.Event{Type: events.TypeAlert, Sandbox: "box", Data: events.Alert{Kind: "b", Message: "2"}})
	st, err := c.Events(ctx, client.EventFilter{Types: []string{"alert"}, LastEventID: strconv.FormatInt(first.Seq, 10), NoReconnect: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ev, err := st.Next()
	if err != nil || ev.Type != "alert" || ev.Data["kind"] != "b" || ev.Sandbox == nil || *ev.Sandbox != "box" {
		t.Errorf("event %+v, %v", ev, err)
	}

	// Secrets and policy through the SDK.
	if s, err := c.PutSecret(ctx, "global", "openai", "sk-sdk-secret"); err != nil || s.Name != "openai" {
		t.Errorf("put secret %+v, %v", s, err)
	}
	if _, err := c.CreatePolicyRule(ctx, api.PolicyRuleCreate{Decision: "allow", Kind: "network", Hosts: []string{"x.example.com"}}); err != nil {
		t.Errorf("create rule: %v", err)
	}
	if res, err := c.CheckPolicy(ctx, api.PolicyCheckRequest{Host: ptr("x.example.com")}); err != nil || res.Decision != "allow" {
		t.Errorf("check %+v, %v", res, err)
	}
	if strings.Contains(string(h.allBodies()), "sk-sdk-secret") || strings.Contains(h.logs.String(), "sk-sdk-secret") {
		t.Error("a secret value leaked")
	}
}
