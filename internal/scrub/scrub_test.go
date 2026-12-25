package scrub

import (
	"encoding/base64"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestURL(t *testing.T) {
	for raw, want := range map[string]string{
		"https://example.com":                          "https://example.com",
		"https://example.com/":                         "https://example.com/",
		"https://example.com:8443/a?b=c":               "https://example.com:8443/[hidden]",
		"https://hooks.example.com/services/T0/B0/XYZ": "https://hooks.example.com/[hidden]",
		"http://me:pa@ss@proxy.example.com:3128":       "http://[hidden]@proxy.example.com:3128",
		"https://example.com?token=x":                  "https://example.com/[hidden]",
		"https://example.com#x":                        "https://example.com/[hidden]",
		"https://example.com/a).":                      "https://example.com/[hidden]).",
		"unix:///run/user/1000/sandpit/sandpitd.sock":  "unix:///run/user/1000/sandpit/sandpitd.sock",
		"registry.example.com/team/claude:1":           "registry.example.com/team/claude:1",
		"":                                             "",
		"://":                                          "://",
	} {
		if got := URL(raw); got != want {
			t.Errorf("URL(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestSecrets(t *testing.T) {
	for in, want := range map[string]string{
		"key sk-ant-api03-abcdefghij used":                 "key [hidden] used",
		"ghp_0123456789abcdef and github_pat_0123456789_a": "[hidden] and [hidden]",
		"AKIAIOSFODNN7EXAMPLE":                             "[hidden]",
		"Authorization: Bearer abc.def-ghi":                "Authorization: [hidden] [hidden]",
		"proxy says Basic dXNlcjpwYXNz":                    "proxy says Basic [hidden]",
		`{"token":"abc def","n":1}`:                        `{"token":"[hidden]","n":1}`,
		`{\"api_key\":\"abc\"}`:                            `{\"api_key\":\"[hidden]\"}`,
		"MY_API_KEY=abc123 next":                           "MY_API_KEY=[hidden] next",
		"password: 'a b'":                                  "password: '[hidden]'",
		"host_credentials: true":                           "host_credentials: true",
		"tokens: 12":                                       "tokens: 12",
		"secrets: 3 loaded":                                "secrets: 3 loaded",
		"the token is not valid":                           "the token is not valid",
		"-----BEGIN OPENSSH PRIVATE KEY-----\nb3Bl\n-----END OPENSSH PRIVATE KEY-----\nx": "[hidden]\nx",
		"-----BEGIN PRIVATE KEY-----\nb3Bl":                                               "[hidden]",
		"get https://u:p@example.com/x?y=z: EOF":                                          "get https://[hidden]@example.com/[hidden]: EOF",
		"b3Bl\nbnNz\n-----END PRIVATE KEY-----\nx":                                        "[hidden]\nx",
		"eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.abc":                                        "[hidden]",
		"sandpit_abcdef012345_0123456789abcdef":                                           "[hidden]",
		"the skill risk-free is fine":                                                     "the skill risk-free is fine",
	} {
		if got := Secrets(in); got != want {
			t.Errorf("Secrets(%q)\n got %q\nwant %q", in, got, want)
		}
	}
}

func testScrubber() *Scrubber {
	return New(Options{
		Secrets:  []string{"hunter2-value", `with "quotes" & more`, "short"},
		User:     "alice",
		UserName: "Alice Example",
		Host:     "alice-laptop",
		Home:     "/home/alice",
		Folders:  map[string]string{"/home/alice/.local/share/sandpit": "<data>"},
		Private:  map[string]string{"/home/alice/work/secret client/app": "<workspace 1>", "/srv/acme": "<workspace 2>"},
		Names:    map[string]string{"claude-acme": "sandbox-1", "acme": "sandbox-2", "claude": "sandbox-3"},
	})
}

func TestText(t *testing.T) {
	s := testScrubber()
	for in, want := range map[string]string{
		"x hunter2-value y": "x [hidden] y",
		base64.StdEncoding.EncodeToString([]byte("hunter2-value")): "[hidden]",
		"q=" + url.QueryEscape(`with "quotes" & more`):             "q=[hidden]",
		`{"v":"with \"quotes\" \u0026 more"}`:                      `{"v":"[hidden]"}`,
		"a short word":                                             "a short word",
		"open /home/alice/.local/share/sandpit/x.json: no":         "open <data>/x.json: no",
		"open /home/alice/.config/gh/hosts.yml":                    "open ~/.config/gh/hosts.yml",
		"open /home/alice/work/x.go: no":                           "open ~/[hidden]: no",
		"cwd /home/alice":                                          "cwd ~",
		"/home/alice2/x and /home/alice":                           "/home/[hidden] and ~",
		`"path":"/home/alice/work/secret client/app/src"`:          `"path":"<workspace 1>"`,
		"/srv/acme/x /srv/acme2":                                   "<workspace 2> /srv/[hidden]",
		"sandbox claude-acme started, acme too":                    "sandbox sandbox-1 started, sandbox-2 too",
		"agent claude":                                             "agent claude",
		"Alice Example (alice) on alice-laptop":                    "[user] ([user]) on [host]",
		"malice alicex xalice":                                     "malice alicex xalice",
		"Alice_x and ALICE-LAPTOP":                                 "[user]_x and [host]",
		"/home/bob/x.go: no":                                       "/home/[hidden]: no",
		`"/Volumes/Work/client/x" and /srv/other/x`:                `"/Volumes/[hidden]" and /srv/[hidden]`,
		"in the guest /home/agent/.claude":                         "in the guest /home/agent/.claude",
		"the lib /usr/lib/home/x":                                  "the lib /usr/lib/home/x",
		"from alice@example.com":                                   "from [email]",
		"from bob@mail.example.com.":                               "from [email].",
	} {
		if got := s.Text(in); got != want {
			t.Errorf("Text(%q)\n got %q\nwant %q", in, got, want)
		}
	}
}

// TestTextWindows checks the paths of Windows, also in a JSON text.
func TestTextWindows(t *testing.T) {
	s := New(Options{Private: map[string]string{`/x/C:\Users\Alice\work`: "<workspace 1>"}})
	for in, want := range map[string]string{
		`open /x/C:\Users\Alice\work\a.go: no`:    `open <workspace 1>: no`,
		`{"p":"/x/C:\\Users\\Alice\\work\\a.go"}`: `{"p":"<workspace 1>"}`,
	} {
		if got := s.Text(in); got != want {
			t.Errorf("Text(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSecretName(t *testing.T) {
	for name, want := range map[string]bool{"GH_TOKEN": true, "ANTHROPIC_API_KEY": true, "AWS_SECRET_ACCESS_KEY": true, "PGPASSWORD": true,
		"DB_PASSWORD": true, "SSH_AUTH_SOCK": false, "PATH": false, "KEYBOARD": false} {
		if got := SecretName(name); got != want {
			t.Errorf("SecretName(%q) = %v", name, got)
		}
	}
}

func TestValue(t *testing.T) {
	in := map[string]any{
		"endpoint": "https://x.example.com/hook/abc", "token": "abc", "api_key": "k", "key_file": "/etc/x.pem",
		"host_credentials": true, "n": 3, "list": []any{"sk-ant-0123456789", map[string]any{"password": "p", "secret": ""}},
		"names": []string{"GH_TOKEN", "https://u:p@h"},
	}
	want := map[string]any{
		"endpoint": "https://x.example.com/[hidden]", "token": Hidden, "api_key": Hidden, "key_file": "/etc/x.pem",
		"host_credentials": true, "n": 3, "list": []any{Hidden, map[string]any{"password": Hidden, "secret": ""}},
		"names": []string{"GH_TOKEN", "https://[hidden]@h"},
	}
	if got := Value(in); !reflect.DeepEqual(got, want) {
		t.Errorf("Value\n got %v\nwant %v", got, want)
	}
}

func FuzzText(f *testing.F) {
	for _, s := range []string{"", "/home/alice/x hunter2-value", "https://a@b/c", `{"token":"\"x"}`, "token='", "-----BEGIN PRIVATE KEY-----", "alice\xff@"} {
		f.Add(s)
	}
	s := testScrubber()
	f.Fuzz(func(t *testing.T, in string) {
		out := s.Text("a " + in + " hunter2-value /home/alice/work b")
		if strings.Contains(out, "hunter2-value") || strings.Contains(out, "/home/alice/work") {
			t.Errorf("Text(%q) = %q", in, out)
		}
		if utf8.ValidString(in) && !utf8.ValidString(out) {
			t.Errorf("Text(%q) is not UTF-8: %q", in, out)
		}
		URL(in)
	})
}

// BenchmarkText scrubs a daemon log.
func BenchmarkText(b *testing.B) {
	line := `{"time":"2026-12-25T03:35:16.697108739Z","level":"INFO","msg":"request","part":"api","path":"/v1/sandboxes","host":"api.example.com","file":"/home/alice/work/x.go"}` + "\n"
	text := strings.Repeat(line, 1<<20/len(line))
	s := testScrubber()
	b.SetBytes(int64(len(text)))
	for b.Loop() {
		s.Text(text)
	}
}
