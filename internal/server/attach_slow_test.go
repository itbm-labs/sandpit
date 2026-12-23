package server

import (
	"context"
	"encoding/json"
	"net"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// A client that stops reading for a while (a pager, or Ctrl-S) gets all
// the output and the exit frame when it reads again. The bridge must not
// drop it after a write time limit: that cut the output, and the CLI then
// exited 0. The pause is longer than the 30 second limit that the bridge
// had.
func TestAttachSlowClientGetsAllOutput(t *testing.T) {
	if testing.Short() {
		t.Skip("the test pauses for 35 seconds")
	}
	t.Parallel()
	const (
		chunk  = 64 << 10
		chunks = 512 // 32 MiB: more than the socket buffers hold
		pause  = 35 * time.Second
	)
	h, _, id := attachHarness(t)
	h.mgr.attach = func(string) (net.Conn, error) {
		a, b := net.Pipe()
		go func() {
			defer b.Close()
			buf := make([]byte, chunk)
			for i := range buf {
				buf[i] = 'x'
			}
			for i := 0; i < chunks; i++ {
				if err := guestproto.WriteTyped(b, guestproto.FrameStdout, buf); err != nil {
					return
				}
			}
			ex, _ := json.Marshal(guestproto.Exit{ExitCode: 0})
			_ = guestproto.WriteTyped(b, guestproto.FrameExit, ex)
			// The guest waits for the bridge to close the stream.
			_, _ = b.Read(make([]byte, 1))
		}()
		return a, nil
	}
	c, _, err := dialAttach(t, h, id, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	c.SetReadLimit(guestproto.MaxFrame)
	time.Sleep(pause)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	got := 0
	for {
		mt, msg, err := c.Read(ctx)
		if err != nil {
			t.Fatalf("after %d of %d bytes: %v", got, chunk*chunks, err)
		}
		if mt != websocket.MessageBinary || len(msg) == 0 {
			continue
		}
		if msg[0] == guestproto.FrameExit {
			if string(msg[1:]) != `{"exit_code":0}` {
				t.Fatalf("exit frame %q", msg[1:])
			}
			break
		}
		got += len(msg) - 1
	}
	if got != chunk*chunks {
		t.Fatalf("got %d bytes, want %d", got, chunk*chunks)
	}
}
