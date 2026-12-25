package sandbox

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/portfwd"
)

func TestDialPort(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "web"), Start: true})
	ctx := context.Background()
	wantErr := func(err error, code, reason string) {
		t.Helper()
		var e *Error
		if !errors.As(err, &e) || e.Code != code || e.Reason != reason || e.Hint == "" {
			t.Errorf("error %#v, want code %s, reason %q and a hint", err, code, reason)
		}
	}

	if err := te.m.CheckPortConnect(ctx, sb.Name); err != nil {
		t.Fatal(err)
	}
	// The context of the dial does not close the connection.
	dctx, cancel := context.WithCancel(ctx)
	c, err := te.m.DialPort(dctx, sb.Name, 3000)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	if _, err := c.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	if err := c.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if b, err := io.ReadAll(c); err != nil || string(b) != "hello" {
		t.Errorf("read %q, %v", b, err)
	}
	c.Close()
	c.Close() // gives its place back only one time

	_, err = te.m.DialPort(ctx, sb.Name, refusedGuestPort)
	wantErr(err, CodeUnavailable, "")
	_, err = te.m.DialPort(ctx, sb.Name, 0)
	wantErr(err, CodeInvalid, "")

	g := te.drv.guest(sb.ID)
	g.mu.Lock()
	g.forwardFail = "connect to port 3000 in the guest: nothing listens on 127.0.0.1 or ::1"
	g.mu.Unlock()
	_, err = te.m.DialPort(ctx, sb.Name, 3000)
	wantErr(err, CodeConflict, ReasonPortClosed)
	g.mu.Lock()
	g.forwardFail = ""
	g.mu.Unlock()

	// The limit. Each failed dial above gave its place back.
	conns := make([]portfwd.GuestConn, 0, MaxPortConns)
	for i := range MaxPortConns {
		c, err := te.m.DialPort(ctx, sb.Name, 3000)
		if err != nil {
			t.Fatalf("connection %d: %v", i, err)
		}
		conns = append(conns, c)
	}
	_, err = te.m.DialPort(ctx, sb.Name, 3000)
	wantErr(err, CodeTooManyRequests, "")
	conns[0].Close()
	c, err = te.m.DialPort(ctx, sb.Name, 3000)
	if err != nil {
		t.Fatalf("after a close: %v", err)
	}
	conns[0] = c

	// The end of the sandbox ends the connections.
	te.mustOp(te.m.Stop(ctx, sb.Name, 0))
	for _, c := range conns {
		_, _ = io.ReadAll(c)
		c.Close()
	}
	_, err = te.m.DialPort(ctx, sb.Name, 3000)
	wantErr(err, CodeConflict, "")
	wantErr(te.m.CheckPortConnect(ctx, sb.Name), CodeConflict, "")
}

// A client that does not close its connection, for example because it does not
// read, must not keep the sandbox in use after a stop.
func TestDialPortStopEndsUse(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "web"), Start: true})
	ctx := context.Background()
	c, err := te.m.DialPort(ctx, sb.Name, 3000)
	if err != nil {
		t.Fatal(err)
	}
	m := te.m.impl
	e, xerr := m.lookup(sb.Name)
	if xerr != nil {
		t.Fatal(xerr)
	}
	users := func() int {
		m.mu.Lock()
		defer m.mu.Unlock()
		return e.users
	}
	if n := users(); n != 1 {
		t.Errorf("%d users with an open connection, want 1", n)
	}
	te.mustOp(te.m.Stop(ctx, sb.Name, 0))
	for end := time.Now().Add(10 * time.Second); users() != 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%d users after the stop, want 0", users())
		}
	}
	c.Close()
	if n := users(); n != 0 {
		t.Errorf("%d users after the Close, want 0", n)
	}
}

// An old guest agent cannot forward ports.
func TestDialPortOldGuest(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "web")})
	te.drv.guest(sb.ID).setForward([]string{guestproto.FeatureAgentFiles}, nil)
	te.mustOp(te.m.Start(context.Background(), sb.Name))
	var e *Error
	if err := te.m.CheckPortConnect(context.Background(), sb.Name); !errors.As(err, &e) || e.Code != CodeUnavailable || e.Hint != oldGuestHint {
		t.Errorf("error %#v", err)
	}
	if _, err := te.m.DialPort(context.Background(), sb.Name, 3000); !errors.As(err, &e) || e.Code != CodeUnavailable {
		t.Errorf("error %#v", err)
	}
}
