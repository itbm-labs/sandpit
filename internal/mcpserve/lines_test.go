package mcpserve

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// TestServeIOBadLines checks that a session goes on after lines that are
// not JSON-RPC messages, and that the log has one line about them, with no
// text of the client.
func TestServeIOBadLines(t *testing.T) {
	fake := clienttest.New(t)
	var logs bytes.Buffer
	srv, err := New(Options{Client: newClient(t, fake), Scope: ScopeRead, Logger: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn}))})
	if err != nil {
		t.Fatal(err)
	}
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	served := make(chan error, 1)
	go func() {
		err := srv.ServeIO(context.Background(), inR, outW)
		outW.Close()
		served <- err
	}()
	out := bufio.NewScanner(outR)
	ask := func(line string) (string, int) {
		t.Helper()
		if _, err := io.WriteString(inW, line+"\n"); err != nil {
			t.Fatal(err)
		}
		if !out.Scan() {
			t.Fatalf("no answer to %q", line)
		}
		var res struct {
			ID    json.RawMessage
			Error struct{ Code int }
		}
		if err := json.Unmarshal(out.Bytes(), &res); err != nil {
			t.Fatalf("answer %q: %v", out.Text(), err)
		}
		return string(res.ID), res.Error.Code
	}
	for _, c := range []struct {
		line, id string
		code     int
	}{
		{"this is secret and not json", "null", -32700},
		{`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`, "1", 0},
		{`{"hello":"world"}`, "null", -32600},
		{"\n[]", "null", -32600},
		{`{"jsonrpc":"2.0","id":2,"method":"ping"}`, "2", 0},
	} {
		if id, code := ask(c.line); id != c.id || code != c.code {
			t.Errorf("answer to %q = ID %s, code %d", c.line, id, code)
		}
	}
	for range maxBadLines - 1 {
		ask("x")
	}
	if _, err := io.WriteString(inW, "x\n"); err != nil {
		t.Fatal(err)
	}
	for out.Scan() {
	}
	if err := <-served; !errors.Is(err, errBadLines) {
		t.Errorf("ServeIO = %v", err)
	}
	if n := strings.Count(logs.String(), "\n"); n != 1 || strings.Contains(logs.String(), "secret") {
		t.Errorf("log = %q", logs.String())
	}
}

// TestMessageLinesTooLong checks that a line over the limit gets an answer,
// and that the next line passes.
func TestMessageLinesTooLong(t *testing.T) {
	msg := `{"jsonrpc":"2.0","method":"x"}`
	var out bytes.Buffer
	m := newMessageLines(strings.NewReader(strings.Repeat("a", 100<<10)+"\n"+msg), &out, 64, slog.New(slog.DiscardHandler))
	got, err := io.ReadAll(m)
	if err != nil || string(got) != msg+"\n" {
		t.Errorf("lines = %q, %v", got, err)
	}
	if !strings.Contains(out.String(), tooLong) {
		t.Errorf("answers = %q", out.String())
	}
}
