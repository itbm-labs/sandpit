package scrub

import (
	"encoding/base64"
	"encoding/json"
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
		"http://[hidden]@example.com/[hidden]":         "http://[hidden]@example.com/[hidden]",
		"https://example.com/[hidden]).":               "https://example.com/[hidden]).",
		"https://example.com/[hidden]x":                "https://example.com/[hidden]",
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
		"Authorization: Bearer abc.def-ghi":                "Authorization: [hidden]",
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

		// A password can have each character that is legal in a URL.
		"use http://bob:Pr0xyPw'Tail99@proxy.example.com:3128 now": "use http://[hidden]@proxy.example.com:3128 now",
		`{"p":"http://bob:Pr0x\u0026yPw@proxy.example.com:3128"}`:  `{"p":"http://[hidden]@proxy.example.com:3128"}`,
		"'http://a.example.com' 'b@c'":                             "'http://a.example.com' 'b@c'",

		// A quote in a JSON text, and in a JSON text in a JSON text.
		`{"password":"abc\"SECRETTAIL","n":1}`:   `{"password":"[hidden]","n":1}`,
		`{\"password\":\"abc\\\"TAIL\",\"n\":1}`: `{\"password\":\"[hidden]\",\"n\":1}`,
		`{\"password\":\"abc\\\\\",\"n\":1}`:     `{\"password\":\"[hidden]\",\"n\":1}`,
		`{"password":"the line is cut`:           `{"password":"[hidden]`,
		"password: 'it''s x' next":               "password: '[hidden]' next",
		"password=ab,cd next":                    "password=[hidden] next",
		"user=x;password=ab;cd;host=y":           "user=x;password=[hidden];host=y",
		"token=ab&next=x":                        "token=[hidden]&next=x",
		"f(token=ab)":                            "f(token=[hidden])",
		"{token: ab, n: 1}":                      "{token: [hidden], n: 1}",
		`{"msg":"password=ab","n":1}`:            `{"msg":"password=[hidden]","n":1}`,
		`{"msg":"password=ab\"cd x","n":1}`:      `{"msg":"password=[hidden] x","n":1}`,
		`{"msg":"password=ab\nnext"}`:            `{"msg":"password=[hidden]\nnext"}`,
		"password=12345678":                      "password=[hidden]",
		"token=":                                 "token=",
		`{"msg":"no token: ","n":1}`:             `{"msg":"no token: ","n":1}`,
		"password=[hidden],tail":                 "password=[hidden]",

		// A header goes to the end of its line.
		"Authorization: token 0123456789\r\nHost: x":   "Authorization: [hidden]\r\nHost: x",
		"Authorization: ApiKey X":                      "Authorization: [hidden]",
		"Cookie: a=b; session=SECRET\nHost: x":         "Cookie: [hidden]\nHost: x",
		`Set-Cookie: a="b"; session="SECRET"`:          "Set-Cookie: [hidden]",
		`curl -H "Cookie: a=b; s=S" https://x.example`: `curl -H "Cookie: [hidden]" https://x.example`,
		`curl -H 'Cookie: a=b; s=S' https://x.example`: `curl -H 'Cookie: [hidden]' https://x.example`,
		`{"Cookie":["a=b; s=\"S\"","c=d"],"n":1}`:      `{"Cookie":[[hidden]],"n":1}`,
		"map[Authorization:[token abc] Host:[x]]":      "map[Authorization:[[hidden]] Host:[x]]",
		`{"d":"GET /\r\nCookie: a=b; s=S\r\nHost: x"}`: `{"d":"GET /\r\nCookie: [hidden]\r\nHost: x"}`,
		`{"d":"Cookie: a=\"b\"; s=S","n":1}`:           `{"d":"Cookie: [hidden]","n":1}`,

		// The value of a flag is the next word.
		"run --token VALUE --x":                  "run --token [hidden] --x",
		"run --api-key 'a b' x":                  "run --api-key '[hidden]' x",
		"run -password abc":                      "run -password [hidden]",
		`["--api-token", "VALUE", "--x", "y"]`:   `["--api-token", "[hidden]", "--x", "y"]`,
		`{"cmd":"x --token VALUE","n":1}`:        `{"cmd":"x --token [hidden]","n":1}`,
		`{"cmd":"[\"--token\",\"VALUE\"]"}`:      `{"cmd":"[\"--token\",\"[hidden]\"]"}`,
		"the flag --token-file x and a--token x": "the flag --token-file x and a--token x",
		"Flags:\n  --token\n  --x":               "Flags:\n  --token\n  --x",
	} {
		if got := Secrets(in); got != want {
			t.Errorf("Secrets(%q)\n got %q\nwant %q", in, got, want)
		}
	}
}

func TestEndpoint(t *testing.T) {
	for raw, want := range map[string]string{
		"":                              "",
		"http://proxy.example.com:3128": "http://proxy.example.com:3128",
		"http://bob:Pr0xyPw'Tail99@proxy.example.com:3128": "http://[hidden]@proxy.example.com:3128",
		"http://bob:!$&'()*+,;=@proxy.example.com:3128":    "http://[hidden]@proxy.example.com:3128",
		"http://me:pa@ss@proxy.example.com:3128":           "http://[hidden]@proxy.example.com:3128",
		"http://token@proxy.example.com":                   "http://[hidden]@proxy.example.com",
		"https://x.example.com/in?token=abc":               "https://x.example.com/[hidden]",
		"https://x.example.com/":                           "https://x.example.com/",
		"https://x.example.com?a=b":                        "https://x.example.com/[hidden]",
		"https://x.example.com#a":                          "https://x.example.com/[hidden]",
		// The variables of a proxy need no scheme.
		"proxy.example.com:3128":        "proxy.example.com:3128",
		"bob:pw@proxy.example.com:3128": "[hidden]@proxy.example.com:3128",
		// A text that is not a URL, or that has the password in the wrong
		// part.
		"http://bob:pa ss@proxy.example.com":  Hidden,
		"http://bob:pa\"ss@proxy.example.com": Hidden,
		"http://bob:12/34@proxy.example.com":  Hidden,
		"http://bob:12?34@proxy.example.com":  Hidden,
		"http://bob:12#34@proxy.example.com":  Hidden,
		"http://":                             Hidden,
	} {
		if got := Endpoint(raw); got != want {
			t.Errorf("Endpoint(%q) = %q, want %q", raw, got, want)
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

// TestTextWindowsFolders checks the paths of Windows. A daemon on Windows has a
// CLI on another system, so the result is the same on each system.
func TestTextWindowsFolders(t *testing.T) {
	s := New(Options{
		User:    "zoe",
		Home:    `C:\Users\Zoe`,
		Folders: map[string]string{`C:\Users\Zoe\AppData\Local\sandpit`: "<data>"},
		Private: map[string]string{`C:\Users\Zoe\work\secret client`: "<workspace 1>", `D:\acme`: "<workspace 2>",
			`\\nas\team\acme`: "<workspace 3>", "/home/zoe/acme": "<workspace 4>", `C:\`: "<drive>"},
	})
	for in, want := range map[string]string{
		`open C:\Users\Zoe\AppData\Local\sandpit\x.json: no`: `open <data>\x.json: no`,
		`{"p":"C:\\Users\\Zoe\\AppData\\Local\\sandpit\\x"}`: `{"p":"<data>\\x"}`,
		`open C:\Users\Zoe\work\secret client\a b\c.go: no`:  `open <workspace 1>: no`,
		`{"p":"C:\\Users\\Zoe\\work\\secret client\\a.go"}`:  `{"p":"<workspace 1>"}`,
		// Windows ignores the case, and takes both separators.
		`open c:/users/zoe/work/Secret Client/a.go: no`: `open <workspace 1>: no`,
		// The path in the sandbox.
		`cd /c/Users/Zoe/work/secret client/src`: `cd <workspace 1>`,
		`{"p":"/d/acme/x"} D:\acme D:\acme2`:     `{"p":"<workspace 2>"} <workspace 2> D:\[hidden]`,
		`open \\NAS\team\acme\x: no`:             `open <workspace 3>: no`,
		// A remote daemon has paths of Unix.
		"open /home/zoe/acme/x: no":                   "open <workspace 4>: no",
		`cwd C:\Users\Zoe`:                            `cwd ~`,
		`open C:\Users\Zoe\.config\gh\hosts.yml`:      `open ~\.config\gh\hosts.yml`,
		`C:\Users\Zoe\AppData\Local\Programs\x.exe`:   `~\AppData\Local\Programs\x.exe`,
		`C:\Users\Zoe\OneDrive - Acme Ltd\a b.go: no`: `~\[hidden] b.go: no`,
		`{"p":"C:\\Users\\Zoe\\One Two\\x","n":1}`:    `{"p":"~\\[hidden]","n":1}`,
		`{"m":"open C:\\Users\\Zoe\\x failed\nnext"}`: `{"m":"open ~\\[hidden] failed\nnext"}`,
		`copy C:\Users\Zoe\x to C:\Program Files\y`:   `copy ~\[hidden] to C:\Program Files\y`,
		// The folders that the caller does not know.
		`C:\Users\Zoe2\x and C:\Users\Bob Ray\x: no`:        `C:\Users\[hidden] and C:\Users\[hidden]: no`,
		`"C:\Users\BOBRAY~1\x" /c/Users/bob/x "E:\acme\x"`:  `"C:\Users\[hidden]" /c/Users/[hidden] "E:\[hidden]"`,
		`open \\srv1\acme docs\x: no`:                       `open \\[hidden]: no`,
		`{"p":"\\\\srv1\\acme\\x"}`:                         `{"p":"\\\\[hidden]"}`,
		`\\.\pipe\sandpitd-S-1-5-21-111-222-333-1001-5371d`: `\\.\pipe\sandpitd-S-1-5-21-[hidden]-5371d`,
		`C:\Program Files\Sandpit\sandpitd.exe`:             `C:\Program Files\Sandpit\sandpitd.exe`,
		`{"p":"C:\\Windows\\Users\\x"}`:                     `{"p":"C:\\Windows\\Users\\x"}`,
	} {
		if got := s.Text(in); got != want {
			t.Errorf("Text(%q)\n got %q\nwant %q", in, got, want)
		}
	}
}

// TestTextWindows checks a path of Unix with backslashes, also in a JSON text.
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
		"names": []string{"GH_TOKEN", "https://u:p@h"}, "tokens": []any{"a", 1, []any{"b"}},
		"args": []any{"--api-token", "PLUGINSECRET", "--x", "y", "--token=EQSECRET", "z"}, "argv": []string{"-password", "x", "y"},
	}
	want := map[string]any{
		"endpoint": "https://x.example.com/[hidden]", "token": Hidden, "api_key": Hidden, "key_file": "/etc/x.pem",
		"host_credentials": true, "n": 3, "list": []any{Hidden, map[string]any{"password": Hidden, "secret": ""}},
		"names": []string{"GH_TOKEN", "https://[hidden]@h"}, "tokens": []any{Hidden, 1, []any{Hidden}},
		"args": []any{"--api-token", Hidden, "--x", "y", "--token=[hidden]", "z"}, "argv": []string{"-password", Hidden, "y"},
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

// FuzzSecrets puts a value with bad characters into each form that Secrets
// knows, as the program that writes the text does.
func FuzzSecrets(f *testing.F) {
	for _, s := range []string{"", "'", `"`, `\`, ",", `\"`, "@", "]", "[hidden]", "'x'", `",x`, "&a=b", "é"} {
		f.Add(s, s)
	}
	const start, end = "Kq7STARTx", "xEND7Kq"
	f.Fuzz(func(t *testing.T, mid, after string) {
		if !utf8.ValidString(mid) || strings.ContainsAny(mid, "\r\n") {
			return
		}
		val := start + mid + end
		b, err := json.Marshal(map[string]string{"a": "b", "password": val, "x": after})
		if err != nil {
			t.Fatal(err)
		}
		again, err := json.Marshal(string(b))
		if err != nil {
			t.Fatal(err)
		}
		header, err := json.Marshal("GET /\r\nCookie: a=b; c=" + val + "\r\nHost: x")
		if err != nil {
			t.Fatal(err)
		}
		proxy := url.URL{Scheme: "http", User: url.UserPassword("bob", val), Host: "proxy.example.com"}
		for _, in := range []string{
			string(b), string(again), string(header), "GET /\r\nCookie: a=b; c=" + val + "\r\nHost: x",
			"password: '" + strings.ReplaceAll(val, "'", "''") + "'\n" + after, "see " + proxy.String() + " " + after,
		} {
			if out := Secrets(in); strings.Contains(out, start) || strings.Contains(out, end) {
				t.Errorf("Secrets(%q) = %q", in, out)
			}
		}
		Endpoint(mid)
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
