package hostopen

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// The test binary is also the fake browser. With these variables set, it
// records its arguments and its standard input, and ends.
const (
	envRecord = "SANDPIT_HOSTOPEN_TEST_RECORD"
	envPrint  = "SANDPIT_HOSTOPEN_TEST_PRINT"
	// envSleep makes the fake browser run until the stop file exists.
	envSleep = "SANDPIT_HOSTOPEN_TEST_SLEEP"
)

// runLong makes the fake browsers of the test run until the end of the
// test. At the end, the test stops them and waits for them, so that the
// temporary folder can go also on Windows.
func runLong(t *testing.T, out string, n int) {
	t.Helper()
	t.Setenv(envSleep, "1")
	t.Cleanup(func() {
		if err := os.WriteFile(out+".stop", nil, 0o600); err != nil {
			t.Error(err)
			return
		}
		waitRecords(t, out, 2*n)
	})
}

// record is one run of the fake browser.
type record struct {
	Name  string   `json:"name"`
	Args  []string `json:"args"`
	Stdin int      `json:"stdin"`
}

func TestMain(m *testing.M) {
	if out := os.Getenv(envRecord); out != "" {
		os.Exit(fakeBrowser(out))
	}
	os.Exit(m.Run())
}

// fakeBrowser records a run. A program whose name starts with "fail" ends
// with the exit status 3.
func fakeBrowser(out string) int {
	name := strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe")
	n, _ := io.Copy(io.Discard, io.LimitReader(os.Stdin, 1<<10))
	b, _ := json.Marshal(record{Name: name, Args: os.Args[1:], Stdin: int(n)})
	f, err := os.OpenFile(out, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err == nil {
		_, _ = f.Write(append(b, '\n'))
		_ = f.Close()
	}
	if os.Getenv(envPrint) != "" {
		fmt.Fprintln(os.Stderr, "opening", os.Args[len(os.Args)-1])
	}
	if os.Getenv(envSleep) != "" {
		// Run until the test makes the stop file, at most 20 seconds, as
		// a browser that starts in the foreground.
		for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			if _, err := os.Stat(out + ".stop"); err == nil {
				break
			}
		}
		b, _ := json.Marshal(record{Name: "ended"})
		if f, err := os.OpenFile(out, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
			_, _ = f.Write(append(b, '\n'))
			_ = f.Close()
		}
	}
	if strings.HasPrefix(name, "fail") {
		return 3
	}
	return 0
}

// fakes makes links to the test binary with the names, and returns their
// paths and the file of the records.
func fakes(t *testing.T, names ...string) (map[string]string, string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	paths := map[string]string{}
	for _, n := range names {
		p := filepath.Join(dir, n)
		if runtime.GOOS == "windows" {
			p += ".exe"
		}
		if err := os.Link(exe, p); err != nil {
			copyFile(t, exe, p)
		}
		paths[n] = p
	}
	out := filepath.Join(dir, "records.jsonl")
	t.Setenv(envRecord, out)
	return paths, out
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	b, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, b, 0o755); err != nil {
		t.Fatal(err)
	}
}

func records(t *testing.T, out string) []record {
	t.Helper()
	f, err := os.Open(out)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var recs []record
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var r record
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			t.Fatalf("record %q: %v", sc.Text(), err)
		}
		recs = append(recs, r)
	}
	return recs
}

func mustURL(t *testing.T, s string) *url.URL {
	t.Helper()
	u, err := url.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// env returns a Getenv that reads only the map.
func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

// lookPaths returns a LookPath that knows only the map, and records the
// names that it is asked for.
type lookPaths struct {
	mu    sync.Mutex
	known map[string]string
	asked []string
}

func (l *lookPaths) look(name string) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.asked = append(l.asked, name)
	if p, ok := l.known[name]; ok {
		return p, nil
	}
	return "", errors.New("not found")
}

const loginURL = "https://claude.com/cai/oauth/authorize?code=true&client_id=abc&state=STATEVALUE123&redirect_uri=http%3A%2F%2Flocalhost%3A4567%2Fcallback"

func noSystem() [][]string { return nil }

// The BROWSER entries: Open skips an entry with a space or %s and a
// relative path, tries a program that fails, and stops at the first
// program that works. Each program gets the URL as its only argument.
func TestOpenBrowserVariable(t *testing.T) {
	paths, out := fakes(t, "failing", "good", "later")
	sep := string(os.PathListSeparator)
	browser := strings.Join([]string{
		"",
		filepath.Join(t.TempDir(), "missing"),
		paths["failing"],
		"firefox %s",
		"sh -c",
		"%s",
		filepath.Join("rel", "browser"),
		"good",
		paths["later"],
	}, sep)
	lp := &lookPaths{known: map[string]string{"good": paths["good"]}}
	o := Opener{Getenv: env(map[string]string{"BROWSER": browser}), LookPath: lp.look, system: noSystem}
	u := mustURL(t, loginURL)
	if err := o.Open(context.Background(), u); err != nil {
		t.Fatalf("Open: %v", err)
	}
	recs := records(t, out)
	if len(recs) != 2 || recs[0].Name != "failing" || recs[1].Name != "good" {
		t.Fatalf("records %+v, want failing then good", recs)
	}
	for _, r := range recs {
		if len(r.Args) != 1 || r.Args[0] != u.String() {
			t.Errorf("%s got the arguments %q, want the URL as one item", r.Name, r.Args)
		}
		if r.Stdin != 0 {
			t.Errorf("%s read %d bytes of standard input, want none", r.Name, r.Stdin)
		}
	}
	if len(lp.asked) != 1 || lp.asked[0] != "good" {
		t.Errorf("LookPath got %q, want only good", lp.asked)
	}
}

// A URL with characters that a shell reads stays one argument, as it is.
func TestOpenURLIsOneArgument(t *testing.T) {
	paths, out := fakes(t, "good")
	raw := "https://example.com/a;b/c$d?x=1&y=$(id)&z=%60id%60;w=a|b&q='q'"
	u := mustURL(t, raw)
	o := Opener{Getenv: env(map[string]string{"BROWSER": paths["good"]}), system: noSystem}
	if err := o.Open(context.Background(), u); err != nil {
		t.Fatalf("Open: %v", err)
	}
	recs := records(t, out)
	if len(recs) != 1 || len(recs[0].Args) != 1 || recs[0].Args[0] != u.String() {
		t.Fatalf("records %+v, want one argument %q", recs, u.String())
	}
}

// The open command setting comes first. Open adds the URL as the last
// argument, and uses no other program.
func TestOpenCommandSetting(t *testing.T) {
	paths, out := fakes(t, "good", "failing", "other")
	u := mustURL(t, loginURL)
	o := Opener{
		Command: []string{paths["good"], "--new-window"},
		Getenv:  env(map[string]string{"BROWSER": paths["other"]}),
		system:  func() [][]string { return [][]string{{paths["other"]}} },
	}
	if err := o.Open(context.Background(), u); err != nil {
		t.Fatalf("Open: %v", err)
	}
	recs := records(t, out)
	if len(recs) != 1 || recs[0].Name != "good" || len(recs[0].Args) != 2 || recs[0].Args[0] != "--new-window" || recs[0].Args[1] != u.String() {
		t.Fatalf("records %+v", recs)
	}

	// A command that fails gives ErrNoOpener, and Open tries no other
	// program.
	o.Command = []string{paths["failing"]}
	err := o.Open(context.Background(), u)
	if !errors.Is(err, ErrNoOpener) {
		t.Fatalf("Open with a failing command: %v, want ErrNoOpener", err)
	}
	if strings.Contains(err.Error(), "STATEVALUE123") || strings.Contains(err.Error(), "client_id") {
		t.Errorf("the error %q has the query of the URL", err)
	}
	if recs := records(t, out); len(recs) != 2 || recs[1].Name != "failing" {
		t.Errorf("records %+v", recs)
	}
}

func TestOpenCommandRelative(t *testing.T) {
	o := Opener{Command: []string{"firefox"}, system: noSystem}
	if err := o.Open(context.Background(), mustURL(t, loginURL)); !errors.Is(err, ErrCommand) {
		t.Fatalf("Open: %v, want ErrCommand", err)
	}
}

func TestOpenRefusesURL(t *testing.T) {
	paths, out := fakes(t, "good")
	o := Opener{Command: []string{paths["good"]}}
	for _, raw := range []string{
		"http://example.com/",
		"https://user:pw@example.com/",
		"https:example.com",
		"file:///etc/passwd",
		"https:///path",
		"https://example.com/" + strings.Repeat("a", MaxURL),
	} {
		if err := o.Open(context.Background(), mustURL(t, raw)); !errors.Is(err, ErrURL) {
			t.Errorf("Open(%.40q): %v, want ErrURL", raw, err)
		}
	}
	if err := o.Open(context.Background(), nil); !errors.Is(err, ErrURL) {
		t.Errorf("Open(nil): %v, want ErrURL", err)
	}
	if recs := records(t, out); len(recs) != 0 {
		t.Errorf("a program ran: %+v", recs)
	}
}

// With no program that works, Open returns ErrNoOpener.
func TestOpenNoOpener(t *testing.T) {
	paths, _ := fakes(t, "failing")
	o := Opener{Getenv: env(map[string]string{"BROWSER": paths["failing"]}), system: noSystem}
	if err := o.Open(context.Background(), mustURL(t, loginURL)); !errors.Is(err, ErrNoOpener) {
		t.Fatalf("Open: %v, want ErrNoOpener", err)
	}
	o = Opener{Getenv: env(nil), system: noSystem}
	if err := o.Open(context.Background(), mustURL(t, loginURL)); !errors.Is(err, ErrNoOpener) {
		t.Fatalf("Open with no program: %v, want ErrNoOpener", err)
	}
}

// The output of a program goes to the log with no query of the URL.
func TestOpenOutputHasNoQuery(t *testing.T) {
	paths, _ := fakes(t, "failing", "good")
	t.Setenv(envPrint, "1")
	var buf syncBuffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	o := Opener{
		Getenv: env(map[string]string{"BROWSER": paths["failing"] + string(os.PathListSeparator) + paths["good"]}),
		Logger: logger,
		system: noSystem,
	}
	if err := o.Open(context.Background(), mustURL(t, loginURL)); err != nil {
		t.Fatalf("Open: %v", err)
	}
	log := buf.String()
	if !strings.Contains(log, "output of the URL opener") || !strings.Contains(log, "[query]") {
		t.Errorf("the log has no output of the programs:\n%s", log)
	}
	for _, secret := range []string{"STATEVALUE123", "client_id=abc", "code=true"} {
		if strings.Contains(log, secret) {
			t.Errorf("the log has %q:\n%s", secret, log)
		}
	}
}

// A program that still runs after Wait counts as a program that works: a
// browser that starts in the foreground.
func TestOpenProgramStillRuns(t *testing.T) {
	paths, out := fakes(t, "good")
	runLong(t, out, 1)
	o := Opener{Command: []string{paths["good"]}, Wait: 300 * time.Millisecond}
	start := time.Now()
	if err := o.Open(context.Background(), mustURL(t, loginURL)); err != nil {
		t.Fatalf("Open: %v", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("Open took %v, want about the Wait time", d)
	}
	waitRecords(t, out, 1)
}

// When ctx ends first, Open returns its error, and the program keeps
// running.
func TestOpenContextEnds(t *testing.T) {
	paths, out := fakes(t, "good")
	runLong(t, out, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	o := Opener{Command: []string{paths["good"]}}
	if err := o.Open(ctx, mustURL(t, loginURL)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Open: %v, want context.DeadlineExceeded", err)
	}
	waitRecords(t, out, 1)
	ctx, cancel = context.WithCancel(context.Background())
	cancel()
	if err := o.Open(ctx, mustURL(t, loginURL)); !errors.Is(err, context.Canceled) {
		t.Fatalf("Open with an ended ctx: %v, want context.Canceled", err)
	}
}

func waitRecords(t *testing.T, out string, n int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for len(records(t, out)) < n {
		if time.Now().After(deadline) {
			t.Fatalf("%d records, want %d", len(records(t, out)), n)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestRedact(t *testing.T) {
	u := mustURL(t, "https://auth.example.com/oauth/authorize?state=abcdef123&scope=a+b&x=1")
	in := "error: cannot open " + u.String() + "\nstate abcdef123, query state=abcdef123&scope=a+b&x=1, decoded scope=a b\x1b[31m"
	got := Redact(in, u)
	for _, bad := range []string{"abcdef123", "\x1b", "\n"} {
		if strings.Contains(got, bad) {
			t.Errorf("Redact kept %q: %q", bad, got)
		}
	}
	if !strings.Contains(got, "https://auth.example.com/oauth/authorize?[query]") {
		t.Errorf("Redact = %q, want the short URL", got)
	}
	long := strings.Repeat("x", 3*maxOutput)
	if got := Redact(long, u); len(got) > maxOutput {
		t.Errorf("Redact kept %d bytes, want at most %d", len(got), maxOutput)
	}
	if got := Redact("no url here", mustURL(t, "https://example.com/")); got != "no url here" {
		t.Errorf("Redact = %q", got)
	}
}

func TestSystemCommands(t *testing.T) {
	lp := &lookPaths{known: map[string]string{"xdg-open": "/opt/bin/xdg-open"}}
	got := systemCommands(lp.look, env(map[string]string{"SystemRoot": `D:\Win`}))
	var want [][]string
	switch runtime.GOOS {
	case "windows":
		want = [][]string{{`D:\Win\System32\rundll32.exe`, "url.dll,FileProtocolHandler"}}
	case "darwin":
		want = [][]string{{"/usr/bin/open"}}
	default:
		want = [][]string{{"/opt/bin/xdg-open"}}
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("systemCommands = %q, want %q", got, want)
	}
	if runtime.GOOS != "windows" && runtime.GOOS != "darwin" {
		if got := systemCommands((&lookPaths{}).look, env(nil)); len(got) != 0 {
			t.Errorf("systemCommands with no xdg-open = %q", got)
		}
	}
}

// On Windows, Open runs only a .exe or .com program: cmd.exe would read
// the URL of a batch file as commands. The other systems run each program.
func TestCheckProgram(t *testing.T) {
	refused := []string{
		`C:\tools\open.bat`, `C:\tools\OPEN.CMD`, `C:\tools\open.bat.`, `C:\tools\open.cmd . `,
		`C:\tools\open.ps1`, `C:\tools\open`, `C:\tools\open.bat:x.exe`,
	}
	for _, p := range refused {
		err := checkProgram(p)
		if runtime.GOOS == "windows" && !errors.Is(err, errProgramType) {
			t.Errorf("checkProgram(%q) = %v, want errProgramType", p, err)
		}
		if runtime.GOOS != "windows" && err != nil {
			t.Errorf("checkProgram(%q) = %v, want nil", p, err)
		}
	}
	for _, p := range []string{`C:\tools\open.exe`, `C:\Windows\System32\RUNDLL32.EXE`, `C:\tools\open.com`, "/usr/bin/xdg-open"} {
		if runtime.GOOS == "windows" && strings.HasPrefix(p, "/") {
			continue
		}
		if err := checkProgram(p); err != nil {
			t.Errorf("checkProgram(%q) = %v, want nil", p, err)
		}
	}
}

// On Windows, a batch file in the setting or in BROWSER never runs.
func TestOpenRefusesBatchFile(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("only Windows runs a batch file with cmd.exe")
	}
	paths, out := fakes(t, "good")
	bat := filepath.Join(t.TempDir(), "open.bat")
	if err := os.WriteFile(bat, []byte("@echo off\r\n\""+paths["good"]+"\" %*\r\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	u := mustURL(t, "https://example.com/?a=1&b=2")
	o := Opener{Command: []string{bat}, system: noSystem}
	if err := o.Open(context.Background(), u); !errors.Is(err, ErrNoOpener) || !strings.Contains(err.Error(), ".exe") {
		t.Fatalf("Open with a batch file: %v, want ErrNoOpener", err)
	}
	o = Opener{Getenv: env(map[string]string{"BROWSER": bat}), system: noSystem}
	if err := o.Open(context.Background(), u); !errors.Is(err, ErrNoOpener) {
		t.Fatalf("Open with a batch file in BROWSER: %v, want ErrNoOpener", err)
	}
	if recs := records(t, out); len(recs) != 0 {
		t.Errorf("the batch file ran: %+v", recs)
	}
}

// The package function Open uses the setting.
func TestOpenFunction(t *testing.T) {
	paths, out := fakes(t, "good")
	u := mustURL(t, loginURL)
	if err := Open(context.Background(), u, []string{paths["good"], "-x"}); err != nil {
		t.Fatalf("Open: %v", err)
	}
	recs := records(t, out)
	if len(recs) != 1 || strings.Join(recs[0].Args, " ") != "-x "+u.String() {
		t.Fatalf("records %+v", recs)
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}
