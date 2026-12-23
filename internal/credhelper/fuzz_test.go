package credhelper

import (
	"errors"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

// marker is in the seeds of the fuzz targets. An error must never have
// it, because an error must never have a part of the output.
const marker = "ZQXJ"

// checkParseError checks the error of a parser: the class ErrBadOutput,
// and no part of the output.
func checkParseError(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, ErrBadOutput) {
		t.Fatalf("err = %v, want ErrBadOutput", err)
	}
	if strings.Contains(err.Error(), marker) {
		t.Fatalf("err = %q has a part of the output", err)
	}
}

// checkClean checks a text that cleanText made.
func checkClean(t *testing.T, s string, max int) {
	t.Helper()
	if len(s) > max+3 || !utf8.ValidString(s) {
		t.Fatalf("text %q is too long or not UTF-8", s)
	}
	for _, r := range s {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' || unicode.Is(unicode.Bidi_Control, r) {
			t.Fatalf("text %q has the control character %U", s, r)
		}
	}
}

func FuzzParseGetOutput(f *testing.F) {
	for _, s := range []string{
		`{"version":1,"value":"tok"}`,
		`{"version":1,"value":"tok","expires_at":"2030-01-02T03:04:05Z"}`,
		`{"version":1,"value":"ZQXJ","extra":"ZQXJ"}`,
		`{"version":1,"value":ZQXJ}`,
		`{"version":1,"value":"\u0000\ud800"}`,
		`{"version":1,"value":"tok"} ZQXJ`,
		`{"version":"ZQXJ"}`,
		`[ZQXJ]`,
		``,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		v, err := ParseGetOutput(data)
		if err != nil {
			checkParseError(t, err)
			return
		}
		if len(v.Data) == 0 || len(v.Data) > MaxValueSize {
			t.Fatalf("value of %d bytes", len(v.Data))
		}
	})
}

func FuzzParseListOutput(f *testing.F) {
	for _, s := range []string{
		`{"version":1,"keys":[{"key":"a","description":"first"},{"key":"b"}]}`,
		`{"version":1,"keys":[{"key":"a"},{"key":"a"}]}`,
		`{"version":1,"keys":[{"key":"ZQXJ\n"}]}`,
		`{"version":1,"keys":[{"key":"a","ZQXJ":1}]}`,
		`{"version":1,"keys":[{"key":"a","description":"\u001b\u2028ZQXJ"}]}`,
		`{"version":1,"keys":null}`,
		`{"version":1,"keys":"ZQXJ"}`,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		keys, err := ParseListOutput(data)
		if err != nil {
			checkParseError(t, err)
			return
		}
		if len(keys) > MaxListKeys {
			t.Fatalf("%d keys", len(keys))
		}
		seen := map[string]bool{}
		for _, k := range keys {
			if !ValidKey(k.Key) || seen[k.Key] {
				t.Fatalf("key %q is not valid or twice", k.Key)
			}
			seen[k.Key] = true
			checkClean(t, k.Description, MaxDescription)
		}
	})
}

func FuzzParseVersionOutput(f *testing.F) {
	for _, s := range []string{
		`{"version":1,"name":"vault","helper_version":"1.2.3"}`,
		`{"version":1,"name":"aws"}`,
		`{"version":1,"name":"ZQXJ"}`,
		`{"version":1,"name":"vault","helper_version":"ZQXJ\n"}`,
		`{"version":1,"name":"vault","ZQXJ":true}`,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		v, err := ParseVersionOutput(data)
		if err != nil {
			checkParseError(t, err)
			return
		}
		if v.Protocol != ProtocolVersion || !ValidName(v.Name) || len(v.HelperVersion) > MaxHelperVersion {
			t.Fatalf("version = %#v", v)
		}
		if v.HelperVersion != "" && !ValidKey(v.HelperVersion) {
			t.Fatalf("helper_version %q is not printable", v.HelperVersion)
		}
	})
}

// FuzzHelperOutput fuzzes the stderr text of a helper for the log: it
// must be clean and short, and it must not have the key or the value.
func FuzzHelperOutput(f *testing.F) {
	f.Add([]byte("no value for op://vault/item\n"), "op://vault/item", []byte("sk-1234"))
	f.Add([]byte("sk-1234 sk-1234\x1b[0m"), "key1", []byte("sk-1234"))
	f.Add([]byte("en]xx"), "en]x", []byte(""))
	f.Add([]byte("a\tb c d"), "a\x00b c d", []byte("v"))
	f.Add([]byte(strings.Repeat("x", 5000)), "kkkk", []byte("vvvv"))
	f.Add([]byte("err: "+strings.Repeat("v", 5000)), "kkkk", []byte(strings.Repeat("v", 6000)))
	f.Add([]byte(`bad request: {"version":1,"key":"a\"b\u003c"}`), `a"b<`, []byte(""))
	f.Fuzz(func(t *testing.T, stderr []byte, key string, value []byte) {
		got := cleanStderr(stderr, []byte(key), value)
		checkClean(t, got, MaxStderrText)
		if got == hiddenStderr {
			return
		}
		for _, sec := range []string{key, string(value)} {
			if sec == "" {
				continue
			}
			for _, form := range secretForms([]byte(sec)) {
				if len(form) >= minRedact && strings.Contains(got, form) {
					t.Fatalf("cleanStderr(%q) = %q has the secret %q", stderr, got, form)
				}
			}
		}
	})
}
