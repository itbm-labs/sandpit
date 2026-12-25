package cli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// testSinks are the event sinks of the fake daemon in the sink tests.
func testSinks() []api.EventSink {
	grpc := api.EventSinkProtocolGRPC
	why := "connect to the collector failed \x1b[2J"
	old := "the collector refused the credential"
	types := []string{"network.decision"}
	last := time.Now().Add(-2 * time.Hour)
	return []api.EventSink{
		{Name: "siem", Type: api.EventSinkTypeOtlp, Protocol: &grpc, Format: api.EventSinkFormatOcsf, State: api.EventSinkStateOk, Locked: true,
			Delivered: ptr(int64(42)), Dropped: ptr(int64(0)), Failed: ptr(int64(1)), Queued: ptr(3), LastSuccess: &last, LastError: &old},
		{Name: "web", Type: api.EventSinkTypeHTTP, Format: api.EventSinkFormatSandpit, Types: &types, State: api.EventSinkStateFailing, LastError: &why},
		{Name: "file", Type: api.EventSinkTypeJsonl, Format: api.EventSinkFormatSandpit, State: api.EventSinkStateOk},
	}
}

// TestSystemSinksLs checks "system sinks ls": the table, -q, the JSON list
// and the empty list.
func TestSystemSinksLs(t *testing.T) {
	h := newHarness(t)
	h.mustRun(0, "system", "sinks", "ls")
	if !strings.Contains(h.out(), "No event sinks") {
		t.Errorf("empty list:\n%s", h.out())
	}
	h.mustRun(0, "--format", "json", "system", "sinks", "ls")
	var list api.EventSinkList
	if err := json.Unmarshal([]byte(h.out()), &list); err != nil || list.Items == nil || len(list.Items) != 0 {
		t.Errorf("empty JSON list: %v\n%s", err, h.out())
	}

	h.srv.SetEventSinks(testSinks())
	h.mustRun(0, "system", "sinks", "ls")
	lines := strings.Split(strings.TrimSpace(h.out()), "\n")
	if len(lines) != 4 || !strings.HasPrefix(lines[0], "NAME") || !strings.Contains(lines[0], "LAST SUCCESS") {
		t.Fatalf("table:\n%s", h.out())
	}
	for _, want := range []string{"siem", "org", "otlp (grpc)", "ocsf", "ok", "42", "3", "2 hours ago"} {
		if !strings.Contains(lines[1], want) {
			t.Errorf("row 1 has not %q: %s", want, lines[1])
		}
	}
	for _, want := range []string{"web", "settings", "http", "failing", "connect to the collector failed"} {
		if !strings.Contains(lines[2], want) {
			t.Errorf("row 2 has not %q: %s", want, lines[2])
		}
	}
	if strings.Contains(h.out(), "\x1b") {
		t.Errorf("the table has a terminal escape: %q", h.out())
	}
	if strings.Contains(lines[1], "refused") {
		t.Errorf("a sink that works shows an old error: %s", lines[1])
	}

	h.mustRun(0, "-q", "system", "sinks", "list")
	if h.out() != "siem\nweb\nfile\n" {
		t.Errorf("-q: %q", h.out())
	}
	h.mustRun(0, "--format", "json", "system", "sinks", "ls")
	if err := json.Unmarshal([]byte(h.out()), &list); err != nil || len(list.Items) != 3 || !list.Items[0].Locked || *list.Items[0].Delivered != 42 {
		t.Errorf("JSON: %v\n%s", err, h.out())
	}
	if code := h.run("system", "sinks", "ls", "extra"); code != 125 {
		t.Errorf("an argument: exit %d", code)
	}
}

// TestSystemSinksCredential checks "system sinks credential": the values
// come from a prompt with no echo or from stdin, never from the command
// line, and no output holds a value.
func TestSystemSinksCredential(t *testing.T) {
	const secret = "Bearer sk-cli-sink-secret"
	t.Run("prompt", func(t *testing.T) {
		h := newHarness(t)
		h.srv.SetEventSinks(testSinks())
		h.term.isTerm = true
		h.term.password = "  " + secret + "\n"
		h.mustRun(0, "system", "sinks", "credential", "siem")
		if got := h.srv.EventSinkCredential("siem"); len(got) != 1 || got["Authorization"] != secret {
			t.Errorf("credential = %v", got)
		}
		if !strings.Contains(h.errs(), "Value of the header Authorization for the sink siem (no echo)") ||
			!strings.Contains(h.errs(), "Set the credential of the event sink siem: Authorization.") {
			t.Errorf("stderr:\n%s", h.errs())
		}
		if strings.Contains(h.out()+h.errs(), "sk-cli") {
			t.Error("the output holds the value")
		}
		if h.term.raw == 0 || h.term.raw != h.term.restored {
			t.Errorf("terminal mode: raw %d, restored %d", h.term.raw, h.term.restored)
		}
	})
	t.Run("stdin", func(t *testing.T) {
		h := newHarness(t)
		h.srv.SetEventSinks(testSinks())
		h.stdin = strings.NewReader(secret + "\r\nteam-a")
		h.mustRun(0, "system", "sinks", "credential", "web", "--header", "Authorization", "--header", "X-Scope-OrgID", "--value-stdin")
		if got := h.srv.EventSinkCredential("web"); got["Authorization"] != secret || got["X-Scope-OrgID"] != "team-a" || len(got) != 2 {
			t.Errorf("credential = %v", got)
		}
		// Without a terminal, the command reads stdin with no flag.
		h.stdin = strings.NewReader("Bearer second\n")
		h.mustRun(0, "system", "sinks", "credential", "web")
		if got := h.srv.EventSinkCredential("web"); got["Authorization"] != "Bearer second" || len(got) != 1 {
			t.Errorf("credential after the second set = %v", got)
		}
		h.mustRun(0, "system", "sinks", "credential", "web", "--remove")
		if got := h.srv.EventSinkCredential("web"); got != nil {
			t.Errorf("credential after --remove = %v", got)
		}
		if !strings.Contains(h.errs(), "Removed the credential of the event sink web.") {
			t.Errorf("stderr:\n%s", h.errs())
		}
	})
	t.Run("errors", func(t *testing.T) {
		h := newHarness(t)
		h.srv.SetEventSinks(testSinks())
		for _, c := range []struct {
			name  string
			stdin string
			term  bool
			args  []string
			code  int
			want  string
		}{
			{"value argument", secret, false, []string{"siem", secret}, 125, "never as arguments"},
			{"no name", secret, false, nil, 125, "takes only the sink NAME"},
			{"remove and header", "", false, []string{"siem", "--remove", "--header", "X"}, 125, "--remove takes no --header"},
			{"same header twice", secret, false, []string{"siem", "--header", "X-Key", "--header", "x-key"}, 125, "more than once"},
			{"empty header", secret, false, []string{"siem", "--header", ""}, 125, "needs a header name"},
			{"unknown sink", secret, false, []string{"nope"}, 125, "no event sink has the name nope"},
			{"jsonl sink", secret, false, []string{"file"}, 125, "only sinks of type otlp and http"},
			{"too few lines", secret + "\n", false, []string{"web", "--header", "A", "--header", "B"}, 125, "stdin has 1 lines, but the command sets 2 headers"},
			{"empty line", "\n", false, []string{"web"}, 125, "the value of the header Authorization is empty"},
			{"no input", "", true, []string{"web", "--no-input"}, 125, "--no-input does not let it ask"},
			{"control character", "Bearer x\x01" + secret, false, []string{"web"}, 125, "the value of the header Authorization has a control character"},
			{"bad value", "Bearer x\u00e9" + secret, false, []string{"web"}, 125, "value of the header Authorization is not valid"},
			{"reserved header", secret, false, []string{"web", "--header", "Host"}, 125, "not allowed in a credential"},
		} {
			t.Run(c.name, func(t *testing.T) {
				h.stdin = strings.NewReader(c.stdin)
				h.term.isTerm = c.term
				args := append([]string{"system", "sinks", "credential"}, c.args...)
				if code := h.run(args...); code != c.code {
					t.Errorf("exit %d, want %d; stderr:\n%s", code, c.code, h.errs())
				}
				if !strings.Contains(h.errs(), c.want) {
					t.Errorf("stderr has not %q:\n%s", c.want, h.errs())
				}
				if strings.Contains(h.out()+h.errs(), "sk-cli") {
					t.Errorf("the output holds the value:\n%s%s", h.out(), h.errs())
				}
			})
		}
		if got := h.srv.EventSinkCredential("web"); got != nil {
			t.Errorf("a refused command set a credential: %v", got)
		}
	})
}

func TestSinkHeaderLines(t *testing.T) {
	for _, c := range []struct {
		in    string
		names []string
		want  []string
		err   string
	}{
		{"a", []string{"A"}, []string{"a"}, ""},
		{"a\n", []string{"A"}, []string{"a"}, ""},
		{"a\r\nb\r\n", []string{"A", "B"}, []string{"a", "b"}, ""},
		{"a b \n", []string{"A"}, []string{"a b "}, ""},
		{"", []string{"A"}, nil, "stdin has 0 lines"},
		{"a\n\n", []string{"A"}, nil, "stdin has 2 lines"},
		{"a\n\nc", []string{"A", "B", "C"}, nil, "header B is empty"},
		{"\r\n", []string{"A"}, nil, "header A is empty"},
		{"\r\r", []string{"A"}, nil, "header A has a control character"},
		{"a\tb\n", []string{"A"}, nil, "header A has a control character"},
		{"a\nb\x7f\n", []string{"A", "B"}, nil, "header B has a control character"},
	} {
		got, err := sinkHeaderLines([]byte(c.in), c.names)
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%q: error %v, want %q", c.in, err, c.err)
			}
			continue
		}
		if err != nil || len(got) != len(c.want) {
			t.Errorf("%q: %q, %v", c.in, got, err)
			continue
		}
		for i := range got {
			if string(got[i]) != c.want[i] {
				t.Errorf("%q: line %d = %q, want %q", c.in, i, got[i], c.want[i])
			}
		}
	}
}

// FuzzSinkHeaderLines checks that sinkHeaderLines never panics, gives one
// value with no line end for each name, and never puts a value in an
// error.
func FuzzSinkHeaderLines(f *testing.F) {
	f.Add([]byte("Bearer abc\r\nteam-a\n"), uint8(2))
	f.Add([]byte(""), uint8(1))
	f.Add([]byte("\n\n\n"), uint8(3))
	f.Add([]byte("secret-value"), uint8(0))
	// A value that is also a word of the error text.
	f.Add([]byte("header"), uint8(0))
	f.Fuzz(func(t *testing.T, b []byte, n uint8) {
		names := make([]string, n%20)
		for i := range names {
			names[i] = "H" + string(rune('a'+i))
		}
		in := bytes.Clone(b)
		got, err := sinkHeaderLines(b, names)
		if !bytes.Equal(in, b) {
			t.Fatal("sinkHeaderLines changed its input")
		}
		// The same lines with each printable byte replaced by "x" give the
		// same result. So the result depends only on the line ends and
		// the control characters, and an error cannot hold a part of a
		// value.
		masked := make([]byte, len(b))
		for i, c := range b {
			masked[i] = c
			if c >= 0x20 && c != 0x7f {
				masked[i] = 'x'
			}
		}
		mgot, merr := sinkHeaderLines(masked, names)
		if (err == nil) != (merr == nil) || (err != nil && err.Error() != merr.Error()) {
			t.Fatalf("the error depends on the values: %v, and %v with the values masked", err, merr)
		}
		if err != nil {
			return
		}
		if len(got) != len(names) || len(mgot) != len(names) {
			t.Fatalf("%d values (%d with the values masked) for %d names", len(got), len(mgot), len(names))
		}
		for i, v := range got {
			if len(v) == 0 || bytes.ContainsAny(v, "\r\n") {
				t.Fatalf("value %q", v)
			}
			if len(v) != len(mgot[i]) {
				t.Fatalf("value %d has %d bytes, but %d with the values masked", i, len(v), len(mgot[i]))
			}
		}
	})
}
