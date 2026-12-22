package security

import (
	"context"
	"log/slog"
	"strings"
)

// droppedPrefixes are the starts of the Wails log messages that the log
// handler drops at all levels. In Wails v3.1.0, "Binding call complete:"
// holds the arguments and the result of a bound call, and "Runtime call:"
// holds the arguments of a runtime call. An argument can be a secret
// value, for example in SecretService.Set.
var droppedPrefixes = []string{"Binding call", "Runtime call"}

// hiddenKeys are attribute keys whose values the log handler replaces
// with HiddenValue in all other records.
var hiddenKeys = map[string]bool{
	"args":   true,
	"result": true,
}

// HiddenValue replaces the value of a hidden attribute.
const HiddenValue = "[hidden]"

// NewLogHandler returns a log handler that gives the records to next,
// except the Wails records about bound calls and runtime calls. It drops
// each record whose message starts with "Binding call" or "Runtime call",
// at all levels. In the other records, it replaces the values of the
// attributes "args" and "result" with "[hidden]".
func NewLogHandler(next slog.Handler) slog.Handler {
	return &logHandler{next: next}
}

type logHandler struct {
	next slog.Handler
}

// Dropped tells if the log handler drops a record with this message.
func Dropped(msg string) bool {
	msg = strings.TrimSpace(msg)
	for _, p := range droppedPrefixes {
		if strings.HasPrefix(msg, p) {
			return true
		}
	}
	return false
}

func (h *logHandler) Enabled(ctx context.Context, l slog.Level) bool {
	return h.next.Enabled(ctx, l)
}

func (h *logHandler) Handle(ctx context.Context, r slog.Record) error {
	if Dropped(r.Message) {
		return nil
	}
	out := slog.NewRecord(r.Time, r.Level, r.Message, r.PC)
	r.Attrs(func(a slog.Attr) bool {
		out.AddAttrs(hideAttr(a))
		return true
	})
	return h.next.Handle(ctx, out)
}

func (h *logHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	clean := make([]slog.Attr, len(attrs))
	for i, a := range attrs {
		clean[i] = hideAttr(a)
	}
	return &logHandler{next: h.next.WithAttrs(clean)}
}

func (h *logHandler) WithGroup(name string) slog.Handler {
	return &logHandler{next: h.next.WithGroup(name)}
}

// hideAttr replaces the value of a hidden attribute, also in groups.
func hideAttr(a slog.Attr) slog.Attr {
	if hiddenKeys[strings.ToLower(a.Key)] {
		return slog.String(a.Key, HiddenValue)
	}
	if a.Value.Kind() == slog.KindGroup {
		group := a.Value.Group()
		clean := make([]any, len(group))
		for i, g := range group {
			clean[i] = hideAttr(g)
		}
		return slog.Group(a.Key, clean...)
	}
	return a
}
