//go:build linux

package agent

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// kitHookUserForTest is the user of most test hooks. As root, the hooks
// run as root, because the agent user cannot open the test folders. With
// no root, a process can only run as the user of the test, which is the
// agent user.
func kitHookUserForTest() string {
	if os.Geteuid() == 0 {
		return guestproto.KitUserRoot
	}
	return guestproto.KitUserAgent
}

// kitCall sends a kit operation with a long time limit.
func (g *testGuest) kitCall(op string) guestproto.Response {
	g.t.Helper()
	return g.kitRequest(guestproto.Request{Op: op, TimeoutMS: 120000})
}

// kitRequest sends a kit request. A response with OK false is a result
// of the test, not a failure of the call: the response keeps the hook
// results.
func (g *testGuest) kitRequest(req guestproto.Request) guestproto.Response {
	g.t.Helper()
	resp, err := g.client.Call(req)
	if err != nil && resp.OK {
		g.t.Fatalf("%s: %v", req.Op, err)
	}
	if err != nil && resp.Error == "" {
		g.t.Fatalf("%s: %v", req.Op, err)
	}
	return resp
}

// TestKitHookEnv checks that a hook gets only the baseline variables and
// its own variables: nothing from the host, the image or Config.Env.
func TestKitHookEnv(t *testing.T) {
	t.Setenv("KIT_HOST_SECRET", "host-value")
	cfg := guestproto.Config{
		Hostname: "kit-host",
		Env:      map[string]string{"CONFIG_VAR": "config"},
		Kit: &guestproto.KitConfig{
			RuntimeEnv: map[string]string{"KIT_RUNTIME": "rt"},
			Install: []guestproto.KitHook{{
				Kit:  "example.com/kit:1",
				Name: "install hook 0: env",
				Argv: []string{"/bin/sh", "-c", "env; pwd"},
				User: kitHookUserForTest(),
				Env:  []string{"DECLARED=yes", "PATH=/evil", "HOME=/evil"},
			}},
		},
	}
	g := startGuest(t, cfg, func(o *options) {
		writeTestFile(t, o.root.path(guestproto.CACertPath), string(testCAPEM(t, "Sandpit test CA")), 0o644)
	})
	resp := g.kitCall(guestproto.OpKitInstall)
	if !resp.OK || len(resp.Kit) != 1 || resp.Kit[0].Exit != 0 {
		t.Fatalf("kit.install = %+v", resp)
	}
	if resp.Kit[0].Name != "install hook 0: env" {
		t.Errorf("result name %q", resp.Kit[0].Name)
	}
	out := string(resp.Kit[0].Output)
	allowed := map[string]bool{"PATH": true, "HOME": true, "HOSTNAME": true, "PWD": true, "OLDPWD": true, "SHLVL": true, "_": true, "DECLARED": true}
	got := map[string]string{}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	for _, line := range lines[:len(lines)-1] {
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			t.Fatalf("bad env line %q in\n%s", line, out)
		}
		if !allowed[k] {
			t.Errorf("the hook got the variable %s", k)
		}
		got[k] = v
	}
	u, err := g.agent.kitHookUser(kitHookUserForTest())
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"PATH": "/usr/local/bin:/usr/bin:/bin", "HOME": u.Home, "HOSTNAME": "kit-host", "DECLARED": "yes"}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
	for _, leak := range []string{"host-value", "config", "image", "rt", "/evil"} {
		if strings.Contains(out, "="+leak+"\n") {
			t.Errorf("the hook environment has the value %q:\n%s", leak, out)
		}
	}
	// The working folder is the home folder of the user, else "/".
	wantDir := u.Home
	if fi, err := os.Stat(u.Home); err != nil || !fi.IsDir() {
		wantDir = "/"
	}
	if pwd := lines[len(lines)-1]; pwd != wantDir {
		t.Errorf("working folder %q, want %q", pwd, wantDir)
	}
}

// TestKitHookTimeout checks the time limit of a hook, and that a hook
// stops before the time limit of the daemon step.
func TestKitHookTimeout(t *testing.T) {
	cfg := guestproto.Config{Kit: &guestproto.KitConfig{
		Install: []guestproto.KitHook{{
			Kit: "example.com/kit:1", Argv: []string{"/bin/sh", "-c", "echo begin; sleep 30"},
			User: kitHookUserForTest(), TimeoutSec: 1,
		}},
		Startup: []guestproto.KitHook{{
			Kit: "example.com/kit:1", Argv: []string{"/bin/sh", "-c", "sleep 30"},
			User: kitHookUserForTest(),
		}},
	}}
	g := startGuest(t, cfg, nil)
	start := time.Now()
	resp := g.kitCall(guestproto.OpKitInstall)
	if resp.OK || len(resp.Kit) != 1 || resp.Kit[0].Exit != kitTimeoutExit {
		t.Fatalf("kit.install = %+v", resp)
	}
	out := string(resp.Kit[0].Output)
	if !strings.HasPrefix(out, "begin\n") || !strings.Contains(out, "did not end in 1s") {
		t.Errorf("output %q", out)
	}
	if d := time.Since(start); d > 15*time.Second {
		t.Errorf("the hook stopped after %s", d)
	}
	if strings.Contains(g.log.String(), "begin") {
		t.Error("the guest log has the output of a hook")
	}

	// The step limit of the request ends the startup hook first: 6 s
	// less the margin of 5 s.
	start = time.Now()
	resp = g.kitRequest(guestproto.Request{Op: guestproto.OpKitStart, TimeoutMS: 6000})
	if resp.OK || len(resp.Kit) != 1 || resp.Kit[0].Exit != kitTimeoutExit {
		t.Fatalf("kit.start = %+v", resp)
	}
	if d := time.Since(start); d > 6*time.Second {
		t.Errorf("the answer came after %s, later than the step limit", d)
	}
}

func TestKitHookLimit(t *testing.T) {
	now := time.Now()
	h := guestproto.KitHook{}
	if got := kitHookLimit(h, time.Minute, time.Time{}, now); got != time.Minute {
		t.Errorf("default limit %s", got)
	}
	h.TimeoutSec = 7
	if got := kitHookLimit(h, time.Minute, time.Time{}, now); got != 7*time.Second {
		t.Errorf("own limit %s", got)
	}
	if got := kitHookLimit(h, time.Minute, now.Add(10*time.Second), now); got != 5*time.Second {
		t.Errorf("limit of the step %s", got)
	}
	if got := kitHookLimit(h, time.Minute, now.Add(time.Second), now); got > 0 {
		t.Errorf("no time is left, but the limit is %s", got)
	}
}

// TestKitHookOutput checks that the result keeps the end of a long output
// and that it has only safe text.
func TestKitHookOutput(t *testing.T) {
	cfg := guestproto.Config{Kit: &guestproto.KitConfig{
		Install: []guestproto.KitHook{
			{Kit: "k", Argv: []string{"/bin/sh", "-c", "head -c 400000 /dev/zero | tr '\\0' a; echo END"}, User: kitHookUserForTest()},
			{Kit: "k", Argv: []string{"/bin/sh", "-c", "printf 'red\\033[31m\\r\\nbad\\377\\n'; exit 3"}, User: kitHookUserForTest()},
			{Kit: "k", Argv: []string{"/bin/sh", "-c", "echo never"}, User: kitHookUserForTest()},
		},
	}}
	g := startGuest(t, cfg, nil)
	resp := g.kitCall(guestproto.OpKitInstall)
	if resp.OK || len(resp.Kit) != 2 {
		t.Fatalf("kit.install = OK %v, %d results, %q", resp.OK, len(resp.Kit), resp.Error)
	}
	long := resp.Kit[0].Output
	if resp.Kit[0].Exit != 0 || len(long) > guestproto.MaxKitHookOutput || !bytes.HasSuffix(long, []byte("aaaEND\n")) {
		t.Errorf("long output: exit %d, %d bytes, end %q", resp.Kit[0].Exit, len(long), long[max(0, len(long)-10):])
	}
	if got := string(resp.Kit[1].Output); resp.Kit[1].Exit != 3 || got != "red [31m\nbad\uFFFD\n" {
		t.Errorf("second hook: exit %d, output %q", resp.Kit[1].Exit, got)
	}
	if err := guestproto.CheckKitHookResults(resp.Kit, 3); err != nil {
		t.Error(err)
	}
	b, _ := json.Marshal(resp)
	if len(b) > guestproto.MaxFrame {
		t.Errorf("the answer has %d bytes", len(b))
	}
	// A hook that cannot start gets exit code 127 and a short reason.
	g2 := startGuest(t, guestproto.Config{Kit: &guestproto.KitConfig{
		Install: []guestproto.KitHook{{Kit: "k", Argv: []string{"/no/such/command"}, User: kitHookUserForTest()}},
	}}, nil)
	resp = g2.kitCall(guestproto.OpKitInstall)
	if resp.OK || len(resp.Kit) != 1 || resp.Kit[0].Exit != kitNoStartExit || !strings.Contains(string(resp.Kit[0].Output), "not an executable file") {
		t.Fatalf("kit.install of a missing command = %+v", resp)
	}
	if strings.Contains(g2.log.String(), "/no/such/command") {
		t.Error("the guest log has the command of a hook")
	}
}

// TestKitInstallOnce checks that the install stops at the first hook that
// fails, and that a second call in the same boot runs nothing.
func TestKitInstallOnce(t *testing.T) {
	dir := t.TempDir()
	m1, m3 := filepath.Join(dir, "one"), filepath.Join(dir, "three")
	hooks := []guestproto.KitHook{
		{Kit: "k", Argv: []string{"/bin/sh", "-c", "echo x >> " + m1}, User: kitHookUserForTest()},
		{Kit: "k", Argv: []string{"/bin/sh", "-c", "exit 0"}, User: kitHookUserForTest()},
		{Kit: "k", Argv: []string{"/bin/sh", "-c", "echo x >> " + m3}, User: kitHookUserForTest()},
	}
	g := startGuest(t, guestproto.Config{Kit: &guestproto.KitConfig{Install: hooks}}, nil)
	resp := g.kitCall(guestproto.OpKitInstall)
	if !resp.OK || len(resp.Kit) != 3 {
		t.Fatalf("kit.install = %+v", resp)
	}
	resp = g.kitCall(guestproto.OpKitInstall)
	if !resp.OK || len(resp.Kit) != 0 {
		t.Fatalf("second kit.install = %+v", resp)
	}
	if got := readTestFile(t, m1); got != "x\n" {
		t.Errorf("the first hook ran %q", got)
	}

	hooks[1].Argv = []string{"/bin/sh", "-c", "exit 4"}
	_ = os.Remove(m1)
	_ = os.Remove(m3)
	g = startGuest(t, guestproto.Config{Kit: &guestproto.KitConfig{Install: hooks}}, nil)
	resp = g.kitCall(guestproto.OpKitInstall)
	if resp.OK || len(resp.Kit) != 2 || resp.Kit[1].Exit != 4 || !strings.Contains(resp.Error, "install hook 2 ended") {
		t.Fatalf("kit.install with a failing hook = %+v", resp)
	}
	if log := g.log.String(); !strings.Contains(log, "kit install hook 1: exit code 0 after") || !strings.Contains(log, "kit install hook 2: exit code 4 after") {
		t.Errorf("guest log %q", log)
	}
	if _, err := os.Stat(m3); err == nil {
		t.Error("a hook after the failing hook ran")
	}
}

func TestTailBuffer(t *testing.T) {
	tb := newTailBuffer(8)
	for _, s := range []string{"abc", "defgh", "ij", "0123456789"} {
		_, _ = tb.Write([]byte(s))
	}
	if got := string(tb.bytes()); got != "23456789" {
		t.Errorf("tail %q", got)
	}
	_, _ = tb.Write([]byte("xy"))
	if got := string(tb.bytes()); got != "456789xy" || tb.total != 22 {
		t.Errorf("tail %q, total %d", got, tb.total)
	}
}

func TestCleanHookOutput(t *testing.T) {
	for _, tc := range []struct {
		in   string
		max  int
		want string
	}{
		{"plain\n", 100, "plain\n"},
		{"a\r\nb\rc", 100, "a\nb\nc"},
		{"bell\a tab\t esc\x1b[0m", 100, "bell  tab\t esc [0m"},
		{"bidi\u202ex\u2066", 100, "bidi x "},
		{"c1\u0085", 100, "c1 "},
		{"0123456789", 4, "6789"},
		{"ééé", 3, "é"},
		{"\xff\xfe", 100, "\uFFFD\uFFFD"},
		{"\xff\xff\xff", 4, "\uFFFD"},
		{"x", 0, ""},
	} {
		got := string(cleanHookOutput([]byte(tc.in), tc.max))
		if got != tc.want {
			t.Errorf("cleanHookOutput(%q, %d) = %q, want %q", tc.in, tc.max, got, tc.want)
		}
	}
}

// TestFitKitResults checks that many large outputs fit in one frame, and
// that the last result keeps its output first.
func TestFitKitResults(t *testing.T) {
	big := bytes.Repeat([]byte("x"), guestproto.MaxKitHookOutput)
	var results []guestproto.KitHookResult
	for range guestproto.MaxKitHooks {
		results = append(results, guestproto.KitHookResult{Name: "hook", Output: big})
	}
	results[len(results)-1].Exit = 1
	out := fitKitResults(results)
	b, err := json.Marshal(guestproto.Response{Error: strings.Repeat("e", 512), Kit: out})
	if err != nil || len(b) > guestproto.MaxFrame {
		t.Fatalf("the answer has %d bytes (%v)", len(b), err)
	}
	if len(out[len(out)-1].Output) != guestproto.MaxKitHookOutput || out[len(out)-1].Exit != 1 {
		t.Errorf("the last result has %d bytes of output", len(out[len(out)-1].Output))
	}
	if len(out[0].Output) != 0 {
		t.Errorf("the first result kept %d bytes", len(out[0].Output))
	}
	if err := guestproto.CheckKitHookResults(out, len(results)); err != nil {
		t.Error(err)
	}
	if &results[0] == &out[0] || len(results[0].Output) != len(big) {
		t.Error("fitKitResults changed its input")
	}
}

func TestKitLaunch(t *testing.T) {
	if got := kitLaunch(nil); got != nil {
		t.Errorf("no kit: %q", got)
	}
	if got := kitLaunch(&guestproto.KitConfig{Interactive: []string{"x"}}); got != nil {
		t.Errorf("no launch: %q", got)
	}
	kc := &guestproto.KitConfig{Launch: []string{"agent", "--flag"}, Interactive: []string{"--tui"}}
	if got := kitLaunch(kc); !slices.Equal(got, []string{"agent", "--flag", "--tui"}) {
		t.Errorf("launch %q", got)
	}
	kc.ImageUser = true
	if got := kitLaunch(kc); !slices.Equal(got, []string{"/bin/bash", "-c", `exec "$@"`, "bash", "agent", "--flag", "--tui"}) {
		t.Errorf("sbx launch %q", got)
	}
	if !slices.Equal(kc.Launch, []string{"agent", "--flag"}) {
		t.Error("kitLaunch changed the config")
	}
}

func TestKitExecEnv(t *testing.T) {
	env := []string{"A=1", "WORKSPACE_DIR=/host", "SANDBOX_NAME=other", "IS_SANDBOX=0", "SHELL=/bin/sh"}
	if got := kitExecEnv(nil, env); !slices.Equal(got, env) {
		t.Errorf("no kit: %q", got)
	}
	plain := kitExecEnv(&guestproto.KitConfig{RuntimeEnv: map[string]string{"B": "2"}}, env)
	if !slices.Equal(plain, []string{"A=1", "B=2", "IS_SANDBOX=0", "SANDBOX_NAME=other", "SHELL=/bin/sh", "WORKSPACE_DIR=/host"}) {
		t.Errorf("no sbx: %q", plain)
	}
	sbx := kitExecEnv(&guestproto.KitConfig{
		ImageUser:  true,
		Shell:      "/bin/bash",
		RuntimeEnv: map[string]string{"IS_SANDBOX": "1", "SANDBOX_NAME": "box", "SANDBOX_ID": "id"},
	}, env)
	if !slices.Equal(sbx, []string{"A=1", "IS_SANDBOX=1", "SANDBOX_ID=id", "SANDBOX_NAME=box", "SHELL=/bin/bash"}) {
		t.Errorf("sbx: %q", sbx)
	}
}

// FuzzKitHookResult checks that any hook output becomes a valid result:
// at most MaxKitHookOutput bytes of safe UTF-8 text, in an answer that
// fits in one frame, and that CheckKitHookResults takes.
func FuzzKitHookResult(f *testing.F) {
	f.Add([]byte("plain output\n"), "hook 0", uint8(1))
	f.Add([]byte("\x1b[31mred\r\n\xff\xfe\u202e"), "name\twith\ncontrol", uint8(3))
	f.Add(bytes.Repeat([]byte("é"), 1000), "ééé", uint8(64))
	f.Add([]byte{}, "", uint8(0))
	// Short clean input that the loop below makes MaxKitHookOutput bytes
	// long.
	f.Add([]byte("0"), "0", uint8('*'))
	f.Fuzz(func(t *testing.T, out []byte, name string, n uint8) {
		count := int(n)%guestproto.MaxKitHooks + 1
		// Make long outputs from the input, as a hook that writes much.
		raw := out
		for len(raw) > 0 && len(raw) < guestproto.MaxKitHookOutput && count > 32 {
			raw = append(raw, raw...)
		}
		cleaned := cleanHookOutput(raw, guestproto.MaxKitHookOutput)
		if len(cleaned) > guestproto.MaxKitHookOutput || !utf8.Valid(cleaned) {
			t.Fatalf("cleanHookOutput gave %d bytes, valid UTF-8 %v", len(cleaned), utf8.Valid(cleaned))
		}
		for _, r := range string(cleaned) {
			if r != '\n' && r != '\t' && (r < 0x20 || r == 0x7f || r >= 0x80 && r < 0xa0 || isBidiControl(r) || r == '\u2028' || r == '\u2029') {
				t.Fatalf("cleanHookOutput kept the character %U", r)
			}
		}
		if bytes.Equal(raw, cleaned) || len(raw) == 0 {
			// Clean short input stays as it is.
		} else if utf8.Valid(raw) && !bytes.ContainsFunc(raw, func(r rune) bool { return r < 0x20 || r >= 0x7f }) && len(raw) <= guestproto.MaxKitHookOutput {
			t.Fatalf("clean ASCII input changed: %d bytes to %d bytes", len(raw), len(cleaned))
		}
		hook := guestproto.KitHook{Name: name}
		results := make([]guestproto.KitHookResult, count)
		for i := range results {
			results[i] = guestproto.KitHookResult{Name: kitHookName(hook), Exit: i, Output: cleaned}
		}
		fitted := fitKitResults(results)
		if err := guestproto.CheckKitHookResults(fitted, count); err != nil {
			t.Fatal(err)
		}
		b, err := json.Marshal(guestproto.Response{Error: strings.Repeat("e", 512), Kit: fitted})
		if err != nil || len(b) > guestproto.MaxFrame {
			t.Fatalf("the answer has %d bytes (%v)", len(b), err)
		}
		for i, r := range fitted {
			if !utf8.Valid(r.Output) || !bytes.HasSuffix(cleaned, r.Output) {
				t.Fatalf("result %d: the output is not the end of the hook output", i)
			}
		}
	})
}
