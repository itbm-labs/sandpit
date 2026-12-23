package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/tokens"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// testTokenValue is a token value of the form of the daemon, with the ID
// abcdefghijklmnop.
var testTokenValue = "sandpit_abcdefghijklmnop_" + strings.Repeat("A", 42) + "E"

func tokenOutput(t testing.TB, mutate func(*api.TokenCreated)) []byte {
	t.Helper()
	tc := api.TokenCreated{Token: api.Token{Id: "abcdefghijklmnop", Name: "laptop-build", Scope: api.TokenScopeRun}, Value: testTokenValue}
	if mutate != nil {
		mutate(&tc)
	}
	b, err := json.MarshalIndent(tc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return append(b, '\n')
}

// tokenOutputErrors are all the errors of parseTokenCreateOutput.
var tokenOutputErrors = []error{
	errTokenOutputSize, errTokenOutputEmpty, errTokenOutputJSON, errTokenOutputValue,
	errTokenOutputID, errTokenOutputScope, errTokenOutputName,
}

func TestParseTokenCreateOutput(t *testing.T) {
	if _, _, err := tokens.Parse(testTokenValue); err != nil {
		t.Fatalf("the test value is not valid: %v", err)
	}
	got, err := parseTokenCreateOutput(tokenOutput(t, nil))
	if err != nil || got.Value != testTokenValue || got.Token.Name != "laptop-build" {
		t.Fatalf("valid output: %+v, %v", got, err)
	}
	for _, tc := range []struct {
		name string
		data []byte
		want error
	}{
		{"empty", nil, errTokenOutputEmpty},
		{"spaces", []byte(" \n\t"), errTokenOutputEmpty},
		{"banner", append([]byte("Welcome!\n"), tokenOutput(t, nil)...), errTokenOutputJSON},
		{"two objects", append(tokenOutput(t, nil), tokenOutput(t, nil)...), errTokenOutputJSON},
		{"trailing text", append(tokenOutput(t, nil), "bye\n"...), errTokenOutputJSON},
		{"array", []byte(`[1]`), errTokenOutputJSON},
		{"no value", tokenOutput(t, func(tc *api.TokenCreated) { tc.Value = "" }), errTokenOutputValue},
		{"bad value", tokenOutput(t, func(tc *api.TokenCreated) { tc.Value = "sandpit_x" }), errTokenOutputValue},
		{"other ID", tokenOutput(t, func(tc *api.TokenCreated) { tc.Token.Id = "bbbbbbbbbbbbbbbb" }), errTokenOutputID},
		{"bad scope", tokenOutput(t, func(tc *api.TokenCreated) { tc.Token.Scope = "root" }), errTokenOutputScope},
		{"bad name", tokenOutput(t, func(tc *api.TokenCreated) { tc.Token.Name = "\x1b[31m" }), errTokenOutputName},
		{"large", bytes.Repeat([]byte(" "), maxBootstrapOutput+1), errTokenOutputSize},
	} {
		_, err := parseTokenCreateOutput(tc.data)
		if !errors.Is(err, tc.want) {
			t.Errorf("%s: error %v, want %v", tc.name, err, tc.want)
		}
		if err != nil && strings.Contains(err.Error(), "AAAA") {
			t.Errorf("%s: the error has the value", tc.name)
		}
	}
}

// FuzzTokenCreateOutput checks that the parser of the output of "sandpit
// token create" on a server never panics, that an accepted output has a
// valid token, and that each error is one of the fixed errors, which never
// contain the output.
func FuzzTokenCreateOutput(f *testing.F) {
	f.Add(tokenOutput(f, nil))
	f.Add(tokenOutput(f, func(tc *api.TokenCreated) { tc.Token.Scope = api.TokenScopeAdmin }))
	f.Add([]byte("Welcome to the server\n{}"))
	f.Add([]byte(`{"token":{"id":"abcdefghijklmnop","name":"a","scope":"read"},"value":"sandpit_abcdefghijklmnop_x"}`))
	f.Add([]byte(`{"value":1}`))
	f.Add([]byte(""))
	f.Fuzz(func(t *testing.T, data []byte) {
		got, err := parseTokenCreateOutput(data)
		if err != nil {
			known := false
			for _, e := range tokenOutputErrors {
				if errors.Is(err, e) {
					known = true
				}
			}
			if !known {
				t.Fatalf("unknown error %v", err)
			}
			return
		}
		id, _, perr := tokens.Parse(got.Value)
		if perr != nil || id != got.Token.Id {
			t.Fatalf("accepted a bad value: %v", perr)
		}
		if _, serr := tokens.ParseScope(string(got.Token.Scope)); serr != nil || !validTokenName(got.Token.Name) {
			t.Fatalf("accepted a bad token: %+v", got.Token)
		}
	})
}

func TestBootstrapTokenName(t *testing.T) {
	long := strings.Repeat("h", 70)
	for _, tc := range []struct{ host, name, want string }{
		{"My-Laptop.example.com", "build", "my-laptop-build"},
		{"laptop", "build", "laptop-build"},
		{"", "build", "sandpit-build"},
		{"...", "build", "sandpit-build"},
		{"Ünïcode box", "b", "n--code-box-b"},
		{long, "build", strings.Repeat("h", 58) + "-build"},
		{"laptop", strings.Repeat("n", 64), strings.Repeat("n", 64)},
		{"laptop", strings.Repeat("n", 62), "l-" + strings.Repeat("n", 62)},
	} {
		got := bootstrapTokenName(tc.host, tc.name)
		if got != tc.want {
			t.Errorf("bootstrapTokenName(%q, %q) = %q, want %q", tc.host, tc.name, got, tc.want)
		}
		if !validTokenName(got) {
			t.Errorf("bootstrapTokenName(%q, %q) = %q is not a valid token name", tc.host, tc.name, got)
		}
		if _, err := client.SSHCommandArgs("ssh://me@b", "sandpit", "token", "create", got); err != nil {
			t.Errorf("the name %q is not safe for ssh: %v", got, err)
		}
	}
}

func TestParseExpiry(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want int64
		ok   bool
	}{
		{"never", 0, true},
		{"0", 0, true},
		{"30d", 30 * 86400, true},
		{"12h", 12 * 3600, true},
		{"90m", 90 * 60, true},
		{"1s", 1, true},
		{"0d", 0, false},
		{"-1h", 0, false},
		{"500ms", 0, false},
		{"36501d", 0, false},
		{"soon", 0, false},
		{"d", 0, false},
	} {
		got, err := parseExpiry(tc.in)
		if (err == nil) != tc.ok || got != tc.want {
			t.Errorf("parseExpiry(%q) = %d, %v", tc.in, got, err)
		}
	}
}

func TestRemoteErrorLines(t *testing.T) {
	msg, hint := remoteErrorLines("Warning: x\nError: first\nError: another token has this name\nHint: Use another name\n")
	if msg != "another token has this name" || hint != "Use another name" {
		t.Errorf("got %q %q", msg, hint)
	}
	if msg, hint := remoteErrorLines("ssh: connect to host b port 22: Connection refused\n"); msg != "" || hint != "" {
		t.Errorf("no error line: %q %q", msg, hint)
	}
	msg, _ = remoteErrorLines("Error: " + strings.Repeat("x", 1000))
	if len(msg) > maxRemoteLine+3 {
		t.Errorf("long line: %d bytes", len(msg))
	}
}

func TestTailAndLimitBuffers(t *testing.T) {
	tb := &tailBuffer{max: 8}
	for _, s := range []string{"abc", "defgh", "ij", strings.Repeat("z", 3)} {
		_, _ = tb.Write([]byte(s))
	}
	if string(tb.buf) != "fghijzzz" {
		t.Errorf("tail %q", tb.buf)
	}
	_, _ = tb.Write([]byte("0123456789"))
	if string(tb.buf) != "23456789" {
		t.Errorf("tail of a large write %q", tb.buf)
	}
	over := 0
	lb := &limitBuffer{max: 4, over: func() { over++ }}
	if _, err := lb.Write([]byte("abcd")); err != nil {
		t.Fatal(err)
	}
	if _, err := lb.Write([]byte("e")); err == nil || !lb.full {
		t.Error("no error past the limit")
	}
	_, _ = lb.Write([]byte("f"))
	if over != 1 || lb.buf.String() != "abcd" {
		t.Errorf("over %d, buffer %q", over, lb.buf.String())
	}
}
