package credhelper

import (
	"errors"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestValidName(t *testing.T) {
	for _, tt := range []struct {
		in   string
		want bool
	}{
		{"vault", true},
		{"1password", true},
		{"aws", true},
		{"my-helper-2", true},
		{strings.Repeat("a", 32), true},
		{strings.Repeat("a", 33), false},
		{"", false},
		{"-vault", false},
		{"Vault", false},
		{"va_ult", false},
		{"va.ult", false},
		{"../x", false},
		{"a/b", false},
		{"a b", false},
	} {
		if got := ValidName(tt.in); got != tt.want {
			t.Errorf("ValidName(%q) = %v, want %v", tt.in, got, tt.want)
		}
	}
}

func TestValidKey(t *testing.T) {
	for _, tt := range []struct {
		in   string
		want bool
	}{
		{"op://Private/GitHub/token", true},
		{"secret/data/app#api key", true},
		{"arn:aws:secretsmanager:eu-west-2:123456789012:secret:app-AbCdEf#token", true},
		{"projects/p/secrets/s/versions/3", true},
		{"vault/naïve", true},
		{strings.Repeat("k", MaxKeyLen), true},
		{strings.Repeat("k", MaxKeyLen+1), false},
		{"", false},
		{"a\nb", false},
		{"a\tb", false},
		{"a\x00b", false},
		{"a\u2028b", false},
		{"\xff", false},
	} {
		if got := ValidKey(tt.in); got != tt.want {
			t.Errorf("ValidKey(%q) = %v, want %v", tt.in, got, tt.want)
		}
	}
}

func TestProgramName(t *testing.T) {
	want := "sandpit-credential-vault"
	if runtime.GOOS == "windows" {
		want += ".exe"
	}
	if got := ProgramName("vault"); got != want {
		t.Errorf("ProgramName = %q, want %q", got, want)
	}
	if n, ok := nameOfProgram(want); !ok || n != "vault" {
		t.Errorf("nameOfProgram(%q) = %q, %v", want, n, ok)
	}
	for _, f := range []string{"sandpit-credential-", "sandpit-credential-Bad" + programSuffix(), "vault", "sandpit-vmm"} {
		if _, ok := nameOfProgram(f); ok {
			t.Errorf("nameOfProgram(%q) is ok", f)
		}
	}
}

func TestEncodeRequests(t *testing.T) {
	if got := string(encodeGetRequest(`a"b<c>`)); got != `{"version":1,"key":"a\"b`+`\u003c`+`c`+`\u003e`+`"}` {
		t.Errorf("get request = %s", got)
	}
	if got := string(encodeListRequest()); got != `{"version":1}` {
		t.Errorf("list request = %s", got)
	}
}

func TestParseGetOutput(t *testing.T) {
	big := strings.Repeat("v", MaxValueSize)
	tests := []struct {
		in      string
		value   string
		expires time.Time
		reason  string
	}{
		{in: `{"version":1,"value":"tok"}`, value: "tok"},
		{in: " \n{\"version\":1,\"value\":\"tok\"}\n", value: "tok"},
		{in: `{"version":1,"value":"tok","expires_at":"2030-01-02T03:04:05+01:00"}`, value: "tok", expires: time.Date(2030, 1, 2, 2, 4, 5, 0, time.UTC)},
		{in: `{"version":1,"value":"` + big + `"}`, value: big},
		{in: `{"version":1,"value":"` + big + `v"}`, reason: "larger than"},
		{in: `{"version":1,"value":""}`, reason: "the value is empty"},
		{in: `{"version":1}`, reason: "has no value"},
		{in: `{"version":1,"value":null}`, reason: "has no value"},
		{in: `{"value":"tok"}`, reason: "protocol version 0"},
		{in: `{"version":2,"value":"tok"}`, reason: "protocol version 2"},
		{in: `{"version":1,"value":"tok","expires_at":"tomorrow"}`, reason: "RFC 3339"},
		{in: `{"version":1,"value":"tok","secretZQXJ":1}`, reason: "does not have"},
		{in: `{"version":1,"value":7}`, reason: `"value" has a value of the wrong type`},
		{in: `{"version":1,"value":"tok"} {}`, reason: "more data"},
		{in: `{"version":1,"value":"tok"`, reason: "ends before"},
		{in: `{"version":1,"value":"tokZQXJ`, reason: "ends before"},
		{in: `["ZQXJ"]`, reason: "not a JSON object"},
		{in: `{"version":1,"value":"a` + "\xff" + `"}`, reason: "not valid UTF-8"},
		{in: ``, reason: "empty"},
		{in: `{"version":1,"value":"tok",ZQXJ}`, reason: "not valid JSON (error at byte"},
		{in: `{"version":1e400,"value":"ZQXJ"}`, reason: `"version" has a value of the wrong type`},
	}
	for _, tt := range tests {
		v, err := ParseGetOutput([]byte(tt.in))
		if tt.reason != "" {
			if !errors.Is(err, ErrBadOutput) || !strings.Contains(err.Error(), tt.reason) {
				t.Errorf("ParseGetOutput(%.60q) err = %v, want %q", tt.in, err, tt.reason)
			}
			if err != nil && strings.Contains(err.Error(), "ZQXJ") {
				t.Errorf("ParseGetOutput(%.60q) err = %v has output", tt.in, err)
			}
			continue
		}
		if err != nil || string(v.Data) != tt.value || !v.ExpiresAt.Equal(tt.expires) {
			t.Errorf("ParseGetOutput(%.60q) = %.20q, %v, %v", tt.in, v.Data, v.ExpiresAt, err)
		}
	}
	over := []byte(`{"version":1,"value":"` + strings.Repeat("x", MaxOutput) + `"}`)
	if _, err := ParseGetOutput(over); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("a large output: err = %v", err)
	}
}

func TestParseListOutput(t *testing.T) {
	keys, err := ParseListOutput([]byte(`{"version":1,"keys":[{"key":"a","description":"The \u001b[31mfirst\u2028 key"},{"key":"b"},{"key":"a","description":"again"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 2 || keys[0] != (Key{Key: "a", Description: "The  [31mfirst  key"}) || keys[1] != (Key{Key: "b"}) {
		t.Errorf("keys = %#v", keys)
	}
	keys, err = ParseListOutput([]byte(`{"version":1}`))
	if err != nil || len(keys) != 0 {
		t.Errorf("no keys: %v, %v", keys, err)
	}
	long := `{"version":1,"keys":[{"key":"a","description":"` + strings.Repeat("d", 1000) + `"}]}`
	if keys, err := ParseListOutput([]byte(long)); err != nil || len(keys[0].Description) > MaxDescription+3 {
		t.Errorf("a long description: %v", err)
	}
	many := `{"version":1,"keys":[` + strings.TrimSuffix(strings.Repeat(`{"key":"k"},`, MaxListKeys+1), ",") + `]}`
	for _, tt := range []struct{ in, reason string }{
		{`{"version":1,"keys":[{"key":""}]}`, "key 1 is not valid"},
		{`{"version":1,"keys":[{"key":"ok"},{"key":"a\nZQXJ"}]}`, "key 2 is not valid"},
		{`{"version":1,"keys":[{"key":"a","value":"ZQXJ"}]}`, "does not have"},
		{`{"version":1,"keys":{"key":"ZQXJ"}}`, `"keys" has a value of the wrong type`},
		{`{"version":3,"keys":[]}`, "protocol version 3"},
		{many, "the limit is 10000"},
	} {
		_, err := ParseListOutput([]byte(tt.in))
		if !errors.Is(err, ErrBadOutput) || !strings.Contains(err.Error(), tt.reason) {
			t.Errorf("ParseListOutput(%.60q) err = %v, want %q", tt.in, err, tt.reason)
		}
		if err != nil && strings.Contains(err.Error(), "ZQXJ") {
			t.Errorf("err = %v has output", err)
		}
	}
}

func TestParseVersionOutput(t *testing.T) {
	v, err := ParseVersionOutput([]byte(`{"version":1,"name":"vault","helper_version":"0.4.0 (linux)"}`))
	if err != nil || v != (VersionInfo{Protocol: 1, Name: "vault", HelperVersion: "0.4.0 (linux)"}) {
		t.Errorf("ParseVersionOutput = %#v, %v", v, err)
	}
	v, err = ParseVersionOutput([]byte(`{"version":1,"name":"aws"}`))
	if err != nil || v.HelperVersion != "" {
		t.Errorf("ParseVersionOutput = %#v, %v", v, err)
	}
	for _, tt := range []struct{ in, reason string }{
		{`{"version":1,"name":"Vault"}`, "the name is not valid"},
		{`{"version":1}`, "the name is not valid"},
		{`{"version":1,"name":"vault","helper_version":"` + strings.Repeat("1", 65) + `"}`, "at most 64"},
		{`{"version":1,"name":"vault","helper_version":"1\n2"}`, "printable"},
		{`{"version":0,"name":"vault"}`, "protocol version 0"},
		{`{"version":1,"name":"vault","build":"ZQXJ"}`, "does not have"},
	} {
		_, err := ParseVersionOutput([]byte(tt.in))
		if !errors.Is(err, ErrBadOutput) || !strings.Contains(err.Error(), tt.reason) {
			t.Errorf("ParseVersionOutput(%.60q) err = %v, want %q", tt.in, err, tt.reason)
		}
		if err != nil && strings.Contains(err.Error(), "ZQXJ") {
			t.Errorf("err = %v has output", err)
		}
	}
}

func TestCleanStderr(t *testing.T) {
	for _, tt := range []struct {
		name    string
		stderr  string
		secrets []string
		want    string
	}{
		{"empty", "", nil, ""},
		{"spaces", " \n\t", nil, ""},
		{"plain", "error: vault is sealed\n", nil, "error: vault is sealed"},
		{"control", "a\x1b[31mb\r\nc", nil, "a [31mb  c"},
		{"key", "no secret at secret/data/app#token here", []string{"secret/data/app#token"}, "no secret at [hidden] here"},
		{"value", "got sk-live-1234 back", []string{"op://x", "sk-live-1234"}, "got [hidden] back"},
		{"short secret", "abc", []string{"ab"}, hiddenStderr},
		{"control in key", "key a\tb c d", []string{"a\x00b c d"}, "key [hidden]"},
		{"secret next to the mark", "en]xx", []string{"en]x"}, hiddenStderr},
		{"long", strings.Repeat("e", 1000), nil, strings.Repeat("e", MaxStderrText) + "..."},
		{"after the limit", strings.Repeat("e", MaxStderr) + "sk-live-1234", nil, strings.Repeat("e", MaxStderrText) + "..."},
		// The MaxStderr limit cuts a long value or key: its start goes.
		{"value at the limit", "err: " + strings.Repeat("S", MaxStderr), []string{strings.Repeat("S", MaxStderr+100)}, "err: [hidden]"},
		{"key at the limit", "no value for " + strings.Repeat("k", MaxKeyLen) + "\n", []string{strings.Repeat("k", MaxKeyLen)}, "no value for [hidden]"},
		{"limit in a character", "err: " + strings.Repeat("\u00e9", MaxStderr), []string{strings.Repeat("\u00e9", MaxStderr)}, "err: [hidden]"},
		// A helper that shows its stdin shows the key in JSON form.
		{"key in JSON", `bad request: {"version":1,"key":"a\"b\u003cc\u003e"}`, []string{`a"b<c>`}, `bad request: {"version":1,"key":"[hidden]"}`},
		{"key in JSON with no HTML escapes", `bad key "a\"b<c>"`, []string{`a"b<c>`}, `bad key "[hidden]"`},
	} {
		var secrets [][]byte
		for _, s := range tt.secrets {
			secrets = append(secrets, []byte(s))
		}
		if got := cleanStderr([]byte(tt.stderr), secrets...); got != tt.want {
			t.Errorf("%s: cleanStderr = %q, want %q", tt.name, got, tt.want)
		}
	}
}

func TestErrorText(t *testing.T) {
	e := &Error{Helper: "vault", Verb: VerbGet, Code: 3, Err: ErrNeedsLogin, Detail: "/secret/path", Stderr: "stderr text", Hint: "a hint"}
	if got := e.Error(); got != `credential helper "vault": the helper needs a login or is locked (exit code 3)` {
		t.Errorf("Error() = %q", got)
	}
	if e.ErrorHint() != "a hint" || !errors.Is(e, ErrNeedsLogin) {
		t.Error("ErrorHint or Unwrap")
	}
	e = &Error{Helper: "vault", Code: -1, Err: ErrBadOutput, Reason: "the value is empty"}
	if got := e.Error(); got != `credential helper "vault": the output of the helper is not valid: the value is empty` {
		t.Errorf("Error() = %q", got)
	}
	for _, class := range []error{ErrNotFound, ErrNeedsLogin, ErrBadRequest, ErrTimeout, ErrNoHelper, ErrBadOutput, ErrFailed} {
		if hintFor("vault", class, time.Second) == "" {
			t.Errorf("no hint for %v", class)
		}
	}
}
