package doctor

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

const sample = `[
  {"name":"runsc","status":"ok","message":"runsc found at /usr/local/bin/runsc"},
  {"name":"daemon","status":"fail","message":"the daemon does not run","hint":"Run: sandpit daemon start"},
  {"name":"ssh agent","status":"info","message":"2 keys","keys":[{"fingerprint":"SHA256:abc","type":"ssh-ed25519","comment":"me@laptop"}]},
  {"name":"x","status":"strange","message":"bad \u001b[31mtext\u202e"}
]`

func TestParse(t *testing.T) {
	checks, err := Parse([]byte(sample))
	if err != nil {
		t.Fatal(err)
	}
	if len(checks) != 4 {
		t.Fatalf("Parse = %d checks", len(checks))
	}
	if c := checks[1]; c.Name != "daemon" || c.Status != StatusFail || c.Hint != "Run: sandpit daemon start" {
		t.Fatalf("check 1 = %+v", c)
	}
	if k := checks[2].Keys; len(k) != 1 || k[0].Comment != "me@laptop" || k[0].Type != "ssh-ed25519" {
		t.Fatalf("keys = %+v", k)
	}
	if c := checks[3]; c.Status != StatusWarn || c.Message != "bad  [31mtext" {
		t.Fatalf("check 3 = %+v", c)
	}
}

func TestParseRefuses(t *testing.T) {
	for _, in := range []string{"", "null x", "{}", `{"name":"x"}`, "not json", `[{"name":1}]`} {
		if _, err := Parse([]byte(in)); err == nil {
			t.Errorf("Parse(%q) = nil, want an error", in)
		}
	}
	if _, err := Parse([]byte("[" + strings.Repeat(" ", MaxOutput) + "]")); err == nil {
		t.Error("Parse of a large output = nil, want an error")
	}
	var b strings.Builder
	b.WriteString("[")
	for i := range MaxChecks + 10 {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(`{"name":"c","status":"ok","message":"m"}`)
	}
	b.WriteString("]")
	checks, err := Parse([]byte(b.String()))
	if err != nil || len(checks) != MaxChecks {
		t.Fatalf("Parse of many checks = %d, %v", len(checks), err)
	}
}

func TestRun(t *testing.T) {
	var gotArgs []string
	run := func(code int, stdout, stderr string, err error) RunFunc {
		return func(ctx context.Context, args ...string) (Result, error) {
			if _, ok := ctx.Deadline(); !ok {
				t.Error("Run gave no deadline")
			}
			gotArgs = args
			return Result{Stdout: []byte(stdout), Stderr: stderr, Code: code}, err
		}
	}
	// Exit code 1 (a check failed) still gives the checks.
	checks, err := Run(context.Background(), run(1, sample, "", nil))
	if err != nil || len(checks) != 4 {
		t.Fatalf("Run(exit 1) = %d checks, %v", len(checks), err)
	}
	if !slices.Equal(gotArgs, []string{"--no-input", "--format", "json", "doctor"}) {
		t.Fatalf("args = %q", gotArgs)
	}
	if _, err := Run(context.Background(), run(0, sample, "", nil)); err != nil {
		t.Fatal(err)
	}
	_, err = Run(context.Background(), run(2, "", "usage text\nerror: unknown flag \x1b[1m--x\n", nil))
	if err == nil || !strings.Contains(err.Error(), "exit code 2") || !strings.Contains(err.Error(), "unknown flag") || strings.Contains(err.Error(), "\x1b") {
		t.Fatalf("Run(exit 2) = %v", err)
	}
	if _, err := Run(context.Background(), run(0, "", "", errors.New("no such file"))); err == nil {
		t.Fatal("Run with a missing CLI = nil, want an error")
	}
}

func FuzzParseDoctor(f *testing.F) {
	f.Add([]byte(sample))
	f.Add([]byte(`[{"name":"\u202e","status":"ok","message":"\xff","keys":[{"fingerprint":"\n"}]}]`))
	f.Add([]byte(`[]`))
	f.Add([]byte(`[{}]`))
	f.Fuzz(func(t *testing.T, data []byte) {
		checks, err := Parse(data)
		if err != nil {
			return
		}
		if len(checks) > MaxChecks {
			t.Fatalf("%d checks", len(checks))
		}
		ok := func(s string, limit int) {
			if !utf8.ValidString(s) || len(s) > limit+3 || strings.ContainsFunc(s, func(r rune) bool {
				return unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) || r == '\u2028' || r == '\u2029'
			}) {
				t.Fatalf("unsafe text %q", s)
			}
		}
		for _, c := range checks {
			switch c.Status {
			case StatusOK, StatusWarn, StatusFail, StatusInfo:
			default:
				t.Fatalf("status %q", c.Status)
			}
			ok(c.Name, 128)
			ok(c.Message, 2048)
			ok(c.Hint, 2048)
			if len(c.Keys) > MaxKeys {
				t.Fatalf("%d keys", len(c.Keys))
			}
			for _, k := range c.Keys {
				ok(k.Fingerprint, 256)
				ok(k.Type, 64)
				ok(k.Comment, 256)
			}
		}
	})
}
