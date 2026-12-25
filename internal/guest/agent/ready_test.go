//go:build linux

package agent

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/yamux"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// startSlowGuest starts a guest whose boot steps end when the test closes
// the channel.
func startSlowGuest(t *testing.T) (*testGuest, chan struct{}) {
	t.Helper()
	hold := make(chan struct{})
	g := startGuest(t, guestproto.Config{}, func(o *options) {
		started := o.started
		o.started = func(a *agent) {
			started(a)
			a.bootStep("wait for the test", func() { <-hold })
		}
	})
	return g, hold
}

func touchRequest(id, file string) guestproto.Request {
	return guestproto.Request{Op: guestproto.OpExecStart, ExecID: id, Argv: []string{"touch", file}, User: execUser()}
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

// TestDropAbandonedRequest checks that a command whose client went away
// before the boot steps ended does not run, and that the command of a client
// that waits runs.
func TestDropAbandonedRequest(t *testing.T) {
	g, hold := startSlowGuest(t)
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	gone, kept := filepath.Join(dir, "gone"), filepath.Join(dir, "kept")

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := g.client.CallContext(ctx, touchRequest("000000000001", gone)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the call of a client that goes away: %v", err)
	}
	waitFor(t, "a log line for the dropped request", func() bool {
		return strings.Contains(g.log.String(), `dropped the request "exec.start"`)
	})

	// A client whose connection ends.
	conn, err := net.Dial("unix", g.opts.listenPath)
	if err != nil {
		t.Fatal(err)
	}
	c, _, err := guestproto.NewClient(conn)
	if err != nil {
		t.Fatal(err)
	}
	lost := make(chan error, 1)
	go func() {
		_, err := c.Call(touchRequest("000000000002", gone))
		lost <- err
	}()
	time.Sleep(100 * time.Millisecond)
	c.Close()
	if err := <-lost; err == nil {
		t.Fatal("a call on a closed session worked")
	}

	waits := make(chan error, 1)
	go func() {
		_, err := g.client.Call(touchRequest("000000000003", kept))
		waits <- err
	}()
	time.Sleep(100 * time.Millisecond)
	health, err := g.client.Call(guestproto.Request{Op: guestproto.OpHealth})
	if err != nil || health.Boot != "wait for the test" {
		t.Fatalf("health while the guest boots: %+v, %v", health, err)
	}
	close(hold)
	if err := <-waits; err != nil {
		t.Fatalf("the call of a client that waits: %v", err)
	}
	waitFor(t, "the file of the command that must run", func() bool { return exists(kept) })
	if exists(gone) {
		t.Error("the command of a client that went away ran")
	}
	if got := g.agent.execs.status("000000000001"); got.OK {
		t.Errorf("the guest has an exec for a dropped request: %+v", got)
	}
	health, err = g.client.Call(guestproto.Request{Op: guestproto.OpHealth})
	if err != nil || health.Boot != "" {
		t.Errorf("health after the boot steps: %+v, %v", health, err)
	}
}

// TestEarlyData checks that the data of a client that does not wait for the
// response is not lost.
func TestEarlyData(t *testing.T) {
	a := &agent{ready: make(chan struct{}), quit: make(chan struct{}), log: newLogger(io.Discard)}
	x, y := net.Pipe()
	client, err := yamux.Client(x, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	server, err := yamux.Server(y, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	for _, early := range []bool{true, false} {
		cs, err := client.OpenStream()
		if err != nil {
			t.Fatal(err)
		}
		if early {
			if _, err := cs.Write([]byte("early ")); err != nil {
				t.Fatal(err)
			}
		}
		ss, err := server.AcceptStream()
		if err != nil {
			t.Fatal(err)
		}
		a.ready = make(chan struct{})
		got := make(chan net.Conn, 1)
		go func() { got <- a.waitReady(guestproto.Request{Op: "x"}, ss) }()
		time.Sleep(50 * time.Millisecond)
		close(a.ready)
		st := <-got
		if st == nil {
			t.Fatalf("early %t: the request was dropped", early)
		}
		if _, err := cs.Write([]byte("late")); err != nil {
			t.Fatal(err)
		}
		cs.Close()
		data, err := io.ReadAll(st)
		want := "late"
		if early {
			want = "early late"
		}
		if err != nil || string(data) != want {
			t.Errorf("early %t: read %q, %v; want %q", early, data, err, want)
		}
	}
}
