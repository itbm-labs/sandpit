package security

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

const secret = "sk-ant-api03-SECRET-VALUE"

func TestLogHandlerDropsCallRecords(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(NewLogHandler(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	method := "github.com/itbm-labs/sandpit/desktop/internal/services.SecretService.Set"
	args := `["user","anthropic","` + secret + `"]`

	// The records of Wails v3.1.0 (messageprocessor_call.go and
	// messageprocessor.go) for a call of SecretService.Set.
	logger.Debug("Binding call started:", "id", "c1", "method", method)
	logger.Debug("Binding call complete:", "id", "c1", "method", method, "args", args, "result", "null")
	logger.Debug("Binding call cancelled:", "id", "c1")
	logger.Debug("Runtime call:", "method", "Clipboard.SetText", "args", `{"text":"`+secret+`"}`)
	// The same messages at higher levels.
	logger.Info("Binding call complete:", "args", args)
	logger.Error("Binding call complete:", "args", args)
	// Other records keep their message, but not args or result.
	logger.Info("other record", "args", secret, "result", secret, "kept", "yes")
	logger.With("args", secret).Info("with record")
	logger.Info("group record", slog.Group("call", slog.String("args", secret), slog.String("ok", "1")))
	logger.WithGroup("g").Info("in group", "Args", secret)

	out := buf.String()
	if strings.Contains(out, secret) {
		t.Fatalf("the log holds the secret:\n%s", out)
	}
	if strings.Contains(out, "Binding call") || strings.Contains(out, "Runtime call") {
		t.Errorf("the log holds a call record:\n%s", out)
	}
	for _, want := range []string{"other record", "kept=yes", "with record", "group record", "call.ok=1", "in group", HiddenValue} {
		if !strings.Contains(out, want) {
			t.Errorf("the log does not hold %q:\n%s", want, out)
		}
	}
}

func TestLogHandlerEnabled(t *testing.T) {
	h := NewLogHandler(slog.NewTextHandler(&bytes.Buffer{}, &slog.HandlerOptions{Level: slog.LevelInfo}))
	if h.Enabled(t.Context(), slog.LevelDebug) || !h.Enabled(t.Context(), slog.LevelInfo) {
		t.Errorf("Enabled does not follow the next handler")
	}
}

func TestDropped(t *testing.T) {
	for _, m := range []string{"Binding call started:", "Binding call complete:", " Runtime call:"} {
		if !Dropped(m) {
			t.Errorf("Dropped(%q) = false", m)
		}
	}
	for _, m := range []string{"Build Info", "The app is connected to the daemon.", "binding"} {
		if Dropped(m) {
			t.Errorf("Dropped(%q) = true", m)
		}
	}
}

func TestCleanText(t *testing.T) {
	cases := []struct {
		in   string
		max  int
		want string
	}{
		{"plain", 100, "plain"},
		{"a\x1b[31mb\nc", 100, "a [31mb c"},
		{"x\u202ey\u2066z\u2028w", 100, "x y z w"},
		{"bad\xffutf8", 100, "bad utf8"},
		{"  spaces  ", 100, "spaces"},
		{"abcdefghij", 5, "abcde..."},
		{"ééé", 3, "é..."},
	}
	for _, c := range cases {
		if got := CleanText(c.in, c.max); got != c.want {
			t.Errorf("CleanText(%q, %d) = %q, want %q", c.in, c.max, got, c.want)
		}
	}
}
