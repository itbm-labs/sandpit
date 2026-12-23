package client

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Microsoft/go-winio"

	"github.com/itbm-labs/sandpit/internal/winsec"
)

// TestNamedPipeClient checks that the client connects to a daemon on a
// named pipe with both host forms, and checks the process on the pipe.
func TestNamedPipeClient(t *testing.T) {
	sid, err := winsec.CurrentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	pipe := fmt.Sprintf("sandpit-client-test-%d-%d", os.Getpid(), time.Now().UnixNano())
	ln, err := winio.ListenPipe(`\\.\pipe\`+pipe, &winio.PipeConfig{SecurityDescriptor: winsec.OwnerOnlySDDL(sid)})
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for _, host := range []string{"npipe:////./pipe/" + pipe, "npipe://./pipe/" + pipe} {
		c, err := New(host)
		if err != nil {
			t.Fatalf("New(%q): %v", host, err)
		}
		if !strings.EqualFold(c.Socket(), `\\.\pipe\`+pipe) {
			t.Errorf("socket %q", c.Socket())
		}
		if _, err := c.Health(ctx); err != nil {
			t.Errorf("%s: health: %v", host, err)
		}
	}

	// No daemon on a pipe: a clear error at once.
	c, err := New("npipe:////./pipe/" + pipe + "-none")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_, err = c.Health(ctx)
	if !errors.Is(err, ErrUnreachable) || !errors.Is(err, errNoPipe) || !strings.Contains(err.Error(), "the named pipe does not exist") {
		t.Errorf("missing pipe: %v", err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("the dial of a missing pipe took %v", d)
	}
}

// The default host of the local daemon is the named pipe of the runtime
// folder.
func TestDefaultHostIsPipe(t *testing.T) {
	t.Setenv("SANDPIT_RUNTIME_DIR", t.TempDir())
	s, err := SocketPath("")
	if err != nil {
		t.Skipf("runtime folder: %v", err)
	}
	if !isPipe(s) || !strings.Contains(s, `sandpitd-S-1-`) {
		t.Errorf("default socket %q", s)
	}
}
