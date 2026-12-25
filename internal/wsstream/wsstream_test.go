package wsstream

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// pair returns the two ends of a connection, and the WebSocket of the client.
func pair(t *testing.T) (client, server *Conn, raw *websocket.Conn) {
	t.Helper()
	ch, end := make(chan *Conn, 1), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		ch <- New(context.Background(), ws)
		<-end
	}))
	raw, _, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	client, server = New(context.Background(), raw), <-ch
	t.Cleanup(func() {
		_ = client.ws.CloseNow()
		_ = server.ws.CloseNow()
		close(end)
		srv.Close()
	})
	return client, server, raw
}

func TestHalfClose(t *testing.T) {
	c, s, _ := pair(t)
	big := bytes.Repeat([]byte("sandpit "), 100_000) // More than one message.
	go func() {
		_, _ = c.Write(big)
		_ = c.CloseWrite()
	}()
	got, err := io.ReadAll(s)
	if err != nil || !bytes.Equal(got, big) {
		t.Fatalf("server read %d bytes, %v", len(got), err)
	}
	// The other direction stays open after the end of the first one.
	if _, err := s.Write([]byte("answer")); err != nil {
		t.Fatal(err)
	}
	if err := s.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(c); err != nil || string(got) != "answer" {
		t.Fatalf("client read %q, %v", got, err)
	}
	if !c.Ended() || !s.Ended() {
		t.Error("the connection did not end")
	}
	if _, err := c.Write([]byte("x")); err == nil {
		t.Error("no error for a write after CloseWrite")
	}
	done := make(chan struct{})
	go func() { _ = c.Close(); close(done) }()
	_ = s.Close()
	<-done
}

func TestAbort(t *testing.T) {
	c, s, _ := pair(t)
	go s.Abort(websocket.StatusInternalError, "the server reset the connection")
	if _, err := io.ReadAll(c); !errors.Is(err, ErrAborted) || !strings.Contains(err.Error(), "reset the connection") {
		t.Errorf("read: %v", err)
	}
	// A close with no end of the data is an abort, not the end of the data.
	c, s, _ = pair(t)
	_ = c.Close()
	if _, err := io.ReadAll(s); !errors.Is(err, ErrAborted) {
		t.Errorf("read: %v", err)
	}
	// After the end of the data, Gone shows the abort.
	c, s, _ = pair(t)
	_ = c.CloseWrite()
	if _, err := io.ReadAll(s); err != nil {
		t.Fatal(err)
	}
	select {
	case <-s.Gone():
		t.Fatal("gone too early")
	default:
	}
	_ = c.Close()
	<-s.Gone()
}

func TestTextMessage(t *testing.T) {
	_, s, raw := pair(t)
	if err := raw.Write(t.Context(), websocket.MessageText, []byte("x")); err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = s.Read(make([]byte, 1)) }()
	if _, _, err := raw.Read(t.Context()); websocket.CloseStatus(err) != websocket.StatusUnsupportedData {
		t.Errorf("client: %v", err)
	}
}

func TestDeadline(t *testing.T) {
	c, _, _ := pair(t)
	_ = c.SetReadDeadline(time.Now().Add(time.Millisecond))
	if _, err := c.Read(make([]byte, 1)); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("read: %v", err)
	}
}
