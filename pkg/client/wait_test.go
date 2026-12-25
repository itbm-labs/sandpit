package client

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// waitServer is a daemon with one operation.
type waitServer struct {
	mu       sync.Mutex
	revision int64
	state    api.OperationState
	progress string
	change   chan struct{}
	// old leaves out the revision and does not wait, as an older daemon.
	old bool
	// stops answers each wait at once, as a daemon that stops.
	stops    bool
	requests int
}

func newWaitServer() *waitServer {
	return &waitServer{revision: 1, state: api.OperationStateRunning, change: make(chan struct{})}
}

func (s *waitServer) set(state api.OperationState, progress string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.revision++
	s.state, s.progress = state, progress
	close(s.change)
	s.change = make(chan struct{})
}

func (s *waitServer) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requests
}

func (s *waitServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	wait, _ := strconv.Atoi(q.Get("wait"))
	revision, _ := strconv.ParseInt(q.Get("revision"), 10, 64)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests++
	for !s.old && !s.stops && s.revision == revision {
		change := s.change
		s.mu.Unlock()
		select {
		case <-change:
		case <-r.Context().Done():
			s.mu.Lock()
			return
		case <-time.After(time.Duration(wait) * time.Second):
			s.mu.Lock()
			http.Error(w, "the client did not send a wait", http.StatusTeapot)
			return
		}
		s.mu.Lock()
	}
	op := api.Operation{Id: "op-1", Kind: api.OperationKindSandboxStart, State: s.state, Progress: ptr(s.progress)}
	if !s.old {
		op.Revision = ptr(s.revision)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(op)
}

// client returns a client that polls an older daemon at an interval of poll.
func (s *waitServer) client(t *testing.T, poll time.Duration) *Client {
	t.Helper()
	// The path of a Unix socket must be short.
	dir, err := os.MkdirTemp("", "sp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "d.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: s, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	c, err := New("unix://"+socket, WithPollInterval(poll, poll))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// TestWaitForChange checks that Wait gets each change at once, with one
// request for each change. The poll interval of an hour would stop the test.
func TestWaitForChange(t *testing.T) {
	s := newWaitServer()
	c := s.client(t, time.Hour)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	seen := make(chan string)
	done := make(chan error, 1)
	go func() {
		op, err := c.Wait(ctx, "op-1", OnProgress(func(o api.Operation) { seen <- string(o.State) + " " + *o.Progress }))
		if err == nil && op.State != api.OperationStateSucceeded {
			err = errors.New("the state is " + string(op.State))
		}
		done <- err
	}()
	want := func(text string) {
		t.Helper()
		select {
		case got := <-seen:
			if got != text {
				t.Fatalf("got %q, want %q", got, text)
			}
		case err := <-done:
			t.Fatalf("Wait ended before %q: %v", text, err)
		}
	}
	want("running ")
	s.set(api.OperationStateRunning, "step 1")
	want("running step 1")
	s.set(api.OperationStateRunning, "step 2")
	want("running step 2")
	s.set(api.OperationStateSucceeded, "step 2")
	want("succeeded step 2")
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if n := s.count(); n != 4 {
		t.Errorf("%d requests, want 4", n)
	}
}

// TestWaitOldDaemon checks that Wait polls a daemon that does not wait.
func TestWaitOldDaemon(t *testing.T) {
	for _, tc := range []struct {
		name string
		s    *waitServer
	}{
		{"older daemon", &waitServer{old: true}},
		{"daemon that stops", &waitServer{stops: true, revision: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.s.state, tc.s.change = api.OperationStateRunning, make(chan struct{})
			c := tc.s.client(t, 20*time.Millisecond)
			const d = 300 * time.Millisecond
			time.AfterFunc(d, func() { tc.s.set(api.OperationStateSucceeded, "") })
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			start := time.Now()
			if _, err := c.Wait(ctx, "op-1"); err != nil {
				t.Fatal(err)
			}
			n, most := tc.s.count(), 3+int(time.Since(start)/(20*time.Millisecond))
			if n < 2 || n > most {
				t.Errorf("%d requests, want 2 to %d", n, most)
			}
		})
	}
}

// TestWaitCancel checks that Wait returns the last operation and the error
// of the context when it ends during a request.
func TestWaitCancel(t *testing.T) {
	s := newWaitServer()
	c := s.client(t, time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	op, err := c.Wait(ctx, "op-1", OnProgress(func(api.Operation) { time.AfterFunc(20*time.Millisecond, cancel) }))
	if !errors.Is(err, context.Canceled) || op == nil || op.State != api.OperationStateRunning {
		t.Fatalf("Wait = %+v, %v; want the running operation and context.Canceled", op, err)
	}
}
