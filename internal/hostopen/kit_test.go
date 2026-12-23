package hostopen

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"strings"
	"testing"
)

// The URLs of the open-url@1 suite of the kit specification, and more.
func TestParseKitURL(t *testing.T) {
	good := []struct{ raw, want string }{
		{"http://example.invalid/accepted", "http://example.invalid/accepted"},
		{"https://example.invalid/accepted", "https://example.invalid/accepted"},
		{"HTTPS://Example.Invalid/Path?Q=1#Frag", "https://example.invalid/Path?Q=1#Frag"},
		{"http://localhost:3000/", "http://localhost:3000/"},
		{"http://127.0.0.1:8080/x", "http://127.0.0.1:8080/x"},
		{"http://[::1]:8080/x", "http://[::1]:8080/x"},
		{"https://example.com", "https://example.com"},
		{"https://example.com./a", "https://example.com./a"},
		{"https://my_host.example.com/a%20b", "https://my_host.example.com/a%20b"},
		{"https://example.com/device?user_code=ABCD-EFGH#token=x", "https://example.com/device?user_code=ABCD-EFGH#token=x"},
		{"https://example.com/a;b/c$d?x=1&y=$(id)", "https://example.com/a;b/c$d?x=1&y=$(id)"},
	}
	for _, g := range good {
		u, err := ParseKitURL(g.raw)
		if err != nil {
			t.Errorf("ParseKitURL(%q): %v", g.raw, err)
			continue
		}
		if u.String() != g.want {
			t.Errorf("ParseKitURL(%q) = %q, want %q", g.raw, u.String(), g.want)
		}
	}
	bad := []struct{ raw, reason string }{
		{"", "empty"},
		{"https://example.com/" + strings.Repeat("a", MaxKitURL), "longer"},
		// Short enough as given, but too long when encoded again.
		{"https://example.com/" + strings.Repeat("<", MaxKitURL/2), "longer"},
		{"file:///tmp/example", "scheme"},
		{"/tmp/example", "file path"},
		{"./example", "file path"},
		{"mailto:user@example.invalid", "scheme"},
		{"javascript:alert(1)", "scheme"},
		{"example.com/a", "not absolute"},
		{"https://", "no host"},
		{"https:///path", "no host"},
		{"https:example.com", "not absolute"},
		{"https://user:password@example.invalid/", "user name"},
		{"https://user@example.invalid/", "user name"},
		{"https://example.invalid/a b", "white space"},
		{"https://example.invalid/a\tb", "white space"},
		{"https://example.invalid/a\nb", "white space"},
		{"https://example.invalid/a\x01b", "control"},
		{"https://example.invalid/a\x7fb", "control"},
		{`https://example.invalid/\path`, "backslash"},
		{`https:\\example.invalid`, "backslash"},
		{"https://exämple.invalid/", "ASCII"},
		{"https://example.invalid/%zz", "not valid"},
		{"https://example.com:/", "port"},
		{"https://example.com:0/", "port"},
		{"https://example.com:65536/", "port"},
		{"https://example.com:08080/", "port"},
		{"https://example.com:http/", "not valid"},
		{"https://[fe80::1%25eth0]/", "IPv6"},
		{"https://[1.2.3.4]/", "valid"},
		{"https://2130706433/", "name or IPv4"},
		{"https://0x7f.1/", "name or IPv4"},
		{"https://1.2.3.04/", "name or IPv4"},
		{"https://example.123/", "name or IPv4"},
		{"https://a..b/", "name or IPv4"},
		{"https://a%2Fb/", "not valid"},
		{"https://" + strings.Repeat("a", 64) + ".com/", "name or IPv4"},
		{"https://e*ample.com/", "name or IPv4"},
	}
	for _, b := range bad {
		u, err := ParseKitURL(b.raw)
		if err == nil {
			t.Errorf("ParseKitURL(%q) = %q, want an error", b.raw, u)
			continue
		}
		if !errors.Is(err, ErrKitURL) {
			t.Errorf("ParseKitURL(%q): %v is not ErrKitURL", b.raw, err)
		}
		reason := KitURLReason(err)
		if !strings.Contains(reason, b.reason) {
			t.Errorf("ParseKitURL(%q): reason %q, want %q", b.raw, reason, b.reason)
		}
		// The error quotes no part of the URL.
		for _, part := range []string{"example", "alert", "/tmp", "eth0", "2130706433"} {
			if strings.Contains(err.Error(), part) {
				t.Errorf("ParseKitURL(%q): the error %q quotes the URL", b.raw, err)
			}
		}
	}
	if KitURLReason(errors.New("other")) != "" {
		t.Error("KitURLReason of another error is not empty")
	}
}

// OpenKit runs the program with the canonical URL as one argument, also
// an http URL, and its log has the host only.
func TestOpenKit(t *testing.T) {
	paths, out := fakes(t, "failing", "good")
	t.Setenv(envPrint, "1")
	var buf syncBuffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	o := Opener{
		Getenv: env(map[string]string{"BROWSER": paths["failing"] + string(os.PathListSeparator) + paths["good"]}),
		Logger: logger,
		system: noSystem,
	}
	if !o.KitAvailable() {
		t.Fatal("KitAvailable is false with two programs")
	}
	raw := "http://example.invalid/device/SECRETPATH?code=SECRETCODE&state=STATEVALUE#SECRETFRAG"
	u, err := ParseKitURL(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := o.OpenKit(context.Background(), u); err != nil {
		t.Fatalf("OpenKit: %v", err)
	}
	recs := records(t, out)
	if len(recs) != 2 || recs[1].Name != "good" || len(recs[1].Args) != 1 || recs[1].Args[0] != raw {
		t.Fatalf("records %+v", recs)
	}
	log := buf.String()
	if !strings.Contains(log, "example.invalid") || !strings.Contains(log, "output of the URL opener") {
		t.Errorf("the log has no host or output:\n%s", log)
	}
	for _, secret := range []string{"SECRETPATH", "SECRETCODE", "STATEVALUE", "SECRETFRAG", "/device"} {
		if strings.Contains(log, secret) {
			t.Errorf("the log has %q:\n%s", secret, log)
		}
	}

	// A URL that ParseKitURL refuses is refused again, and no program runs.
	for _, s := range []string{"file:///etc/passwd", "https://user:pw@example.com/"} {
		if err := o.OpenKit(context.Background(), mustURL(t, s)); !errors.Is(err, ErrKitURL) {
			t.Errorf("OpenKit(%q): %v", s, err)
		}
	}
	if err := o.OpenKit(context.Background(), nil); !errors.Is(err, ErrKitURL) {
		t.Errorf("OpenKit(nil): %v", err)
	}
	if n := len(records(t, out)); n != 2 {
		t.Errorf("%d runs after the refused URLs, want 2", n)
	}

	none := Opener{Getenv: env(nil), system: noSystem}
	if none.KitAvailable() {
		t.Error("KitAvailable is true with no program")
	}
	if err := none.OpenKit(context.Background(), u); !errors.Is(err, ErrNoOpener) {
		t.Errorf("OpenKit with no program: %v", err)
	}
	if (Opener{Command: []string{"relative"}, system: noSystem}).KitAvailable() {
		t.Error("KitAvailable is true with a relative open command")
	}
}

// OpenKit stops at the end of the context.
func TestOpenKitContextEnds(t *testing.T) {
	paths, _ := fakes(t, "good")
	o := Opener{Getenv: env(map[string]string{"BROWSER": paths["good"]}), system: noSystem}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	u, err := ParseKitURL("https://example.com/")
	if err != nil {
		t.Fatal(err)
	}
	if err := o.OpenKit(ctx, u); !errors.Is(err, context.Canceled) {
		t.Errorf("OpenKit with an ended context: %v", err)
	}
}

func TestRedactKit(t *testing.T) {
	u, err := ParseKitURL("https://example.com/oauth/device?user_code=WXYZ-1234&x=1#access_token=TOKENVALUE")
	if err != nil {
		t.Fatal(err)
	}
	in := "cannot open " + u.String() + "\nquery user_code=WXYZ-1234\x1b[31m path /oauth/device frag access_token=TOKENVALUE"
	got := RedactKit(in, u)
	for _, secret := range []string{"WXYZ-1234", "TOKENVALUE", "/oauth/device", "\x1b"} {
		if strings.Contains(got, secret) {
			t.Errorf("RedactKit kept %q: %q", secret, got)
		}
	}
	if !strings.Contains(got, "https://example.com/[...]") {
		t.Errorf("RedactKit = %q", got)
	}
	if got := RedactKit("text\x00", nil); got != "text" {
		t.Errorf("RedactKit with no URL = %q", got)
	}
}

// FuzzParseKitURL checks that ParseKitURL never panics, and that a URL it
// accepts is an http or https URL with a host and no user, whose canonical
// form has only printable ASCII with no backslash and is accepted again
// with the same form.
func FuzzParseKitURL(f *testing.F) {
	for _, s := range []string{
		"http://example.invalid/accepted", "https://example.invalid/accepted", "https://", "file:///tmp/example",
		"/tmp/example", "mailto:user@example.invalid", "https://user:password@example.invalid/",
		"https://example.invalid/a b", `https://example.invalid/\path`, "https://example.invalid/\t",
		"http://[::1]:80/a?b#c", "HTTP://A.B:65535", "https://a/%41%zz", "https://x/{}|^`\"<>",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		u, err := ParseKitURL(raw)
		if err != nil {
			if !errors.Is(err, ErrKitURL) || KitURLReason(err) == "" {
				t.Fatalf("error %v is not an ErrKitURL with a reason", err)
			}
			if u != nil {
				t.Fatal("a URL with an error")
			}
			return
		}
		if u.Scheme != "http" && u.Scheme != "https" || u.Host == "" || u.User != nil || u.Opaque != "" {
			t.Fatalf("accepted %q as %#v", raw, u)
		}
		s := u.String()
		if !strings.HasPrefix(s, u.Scheme+"://") {
			t.Fatalf("the canonical form %q of %q does not start with the scheme", s, raw)
		}
		for i := 0; i < len(s); i++ {
			if c := s[i]; c <= ' ' || c >= 0x7f || c == '\\' {
				t.Fatalf("the canonical form %q of %q has the byte %#x", s, raw, c)
			}
		}
		if len(s) > MaxKitURL {
			t.Fatalf("the canonical form of %q has %d bytes, more than MaxKitURL", raw, len(s))
		}
		v, err := ParseKitURL(s)
		if err != nil {
			t.Fatalf("the canonical form %q of %q is refused: %v", s, raw, err)
		}
		if v.String() != s {
			t.Fatalf("the canonical form %q of %q is %q the second time", s, raw, v.String())
		}
	})
}
