package audit

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/events"
)

func openTest(t *testing.T, opts Options) *Log {
	t.Helper()
	if opts.Path == "" {
		opts.Path = filepath.Join(t.TempDir(), "state", "audit.jsonl")
	}
	l, err := Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l
}

// checkPrivate checks that only the user can read and write the log. Windows
// has no such file mode: Go gives 0666 there for each file that is not
// read-only.
func checkPrivate(t *testing.T, fi os.FileInfo) {
	t.Helper()
	want := os.FileMode(0o600)
	if runtime.GOOS == "windows" {
		want = 0o666
	}
	if got := fi.Mode().Perm(); got != want {
		t.Errorf("mode of %s: %v, want %v", fi.Name(), got, want)
	}
}

func TestWriteAndQuery(t *testing.T) {
	bus := events.NewBus(0)
	evs, cancel := bus.Subscribe(events.Filter{Types: []string{events.TypeNetworkDecision}})
	defer cancel()
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	l := openTest(t, Options{Path: path, Bus: bus})

	t0 := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	l.Write(Record{Time: t0, Sandbox: "box", Host: "api.github.com", IP: "140.82.112.5", Port: 443,
		PathType: PathIntercepted, Decision: "allow", RuleID: "balanced:github", Method: "GET",
		Path: "/repos/x?access_token=secret#frag", Status: 200, BytesSent: 10, BytesReceived: 20, DurationMS: 5})
	l.Write(Record{Sandbox: "other", Host: "evil.example", Port: 443, PathType: PathTransparent, Decision: "deny", RuleID: "preset:default-deny"})

	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	checkPrivate(t, fi)
	data, _ := os.ReadFile(path)
	if strings.Contains(string(data), "secret") || strings.Contains(string(data), "frag") {
		t.Errorf("the log has the query string:\n%s", data)
	}
	if n := bytes.Count(data, []byte("\n")); n != 2 {
		t.Errorf("%d lines", n)
	}

	got, err := l.Query(Query{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("%d records", len(got))
	}
	r := got[0]
	if !r.Time.Equal(t0) || r.Kind != KindNetwork || r.Path != "/repos/x" || r.Status != 200 || r.BytesReceived != 20 || r.IP != "140.82.112.5" {
		t.Errorf("record %+v", r)
	}
	if got[1].Time.IsZero() || got[1].Time.Location() != time.UTC {
		t.Errorf("Write did not set the time: %v", got[1].Time)
	}

	for i := range 2 {
		select {
		case ev := <-evs:
			rec, ok := ev.Data.(Record)
			if !ok || ev.Sandbox != rec.Sandbox || ev.Sandbox == "" {
				t.Errorf("event %d: %+v", i, ev)
			}
			if rec.Path == "/repos/x?access_token=secret#frag" {
				t.Error("the event has the query string")
			}
		case <-time.After(5 * time.Second):
			t.Fatal("no event")
		}
	}
}

func TestQueryFilters(t *testing.T) {
	l := openTest(t, Options{})
	base := time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)
	for i := range 300 {
		sb := []string{"a", "b", "c"}[i%3]
		dec := "allow"
		if i%2 == 1 {
			dec = "deny"
		}
		l.Write(Record{Time: base.Add(time.Duration(i) * time.Second), Sandbox: sb, Host: fmt.Sprintf("h%d.example", i), Port: 443, Decision: dec, RuleID: "x"})
	}
	tests := []struct {
		q     Query
		n     int
		first string
		last  string
	}{
		{Query{}, 100, "h200.example", "h299.example"},
		{Query{Limit: 5}, 5, "h295.example", "h299.example"},
		{Query{Limit: 1000}, 300, "h0.example", "h299.example"},
		{Query{Sandbox: "a"}, 100, "h0.example", "h297.example"},
		{Query{Sandbox: "a", Limit: 2}, 2, "h294.example", "h297.example"},
		{Query{Decision: "deny", Limit: 3}, 3, "h295.example", "h299.example"},
		{Query{Sandbox: "b", Decision: "allow", Limit: 1000}, 50, "h4.example", "h298.example"},
		{Query{Since: base.Add(290 * time.Second), Limit: 1000}, 10, "h290.example", "h299.example"},
		{Query{Until: base.Add(9 * time.Second), Limit: 1000}, 10, "h0.example", "h9.example"},
		{Query{Since: base.Add(100 * time.Second), Until: base.Add(199 * time.Second), Limit: 5}, 5, "h195.example", "h199.example"},
		{Query{Sandbox: "nobody"}, 0, "", ""},
		{Query{Decision: "ask"}, 0, "", ""},
	}
	for _, tt := range tests {
		got, err := l.Query(tt.q)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != tt.n {
			t.Errorf("Query(%+v): %d records, want %d", tt.q, len(got), tt.n)
			continue
		}
		if tt.n == 0 {
			continue
		}
		if got[0].Host != tt.first || got[len(got)-1].Host != tt.last {
			t.Errorf("Query(%+v): %s .. %s, want %s .. %s", tt.q, got[0].Host, got[len(got)-1].Host, tt.first, tt.last)
		}
		for i := 1; i < len(got); i++ {
			if got[i].Time.Before(got[i-1].Time) {
				t.Errorf("Query(%+v): not oldest first", tt.q)
				break
			}
		}
		for _, r := range got {
			if tt.q.Sandbox != "" && r.Sandbox != tt.q.Sandbox || tt.q.Decision != "" && r.Decision != tt.q.Decision {
				t.Errorf("Query(%+v) returned %+v", tt.q, r)
			}
		}
	}
}

func TestRotation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	l := openTest(t, Options{Path: path, MaxBytes: 2000})
	for i := range 100 {
		l.Write(Record{Sandbox: "box", Host: fmt.Sprintf("h%03d.example", i), Port: 443, Decision: "allow", RuleID: "r"})
	}
	cur, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	old, err := os.Stat(path + ".1")
	if err != nil {
		t.Fatalf("no rotated file: %v", err)
	}
	if cur.Size() > 2000 || old.Size() > 2000 {
		t.Errorf("sizes %d and %d, limit 2000", cur.Size(), old.Size())
	}
	checkPrivate(t, old)
	checkPrivate(t, cur)
	got, err := l.Query(Query{Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) == 0 || len(got) >= 100 {
		t.Fatalf("%d records; the log keeps only two files", len(got))
	}
	// The records are the newest ones, oldest first, with no gap.
	last := 99
	for i := len(got) - 1; i >= 0; i-- {
		if want := fmt.Sprintf("h%03d.example", last); got[i].Host != want {
			t.Fatalf("record %d is %s, want %s", i, got[i].Host, want)
		}
		last--
	}
	// Records from both files.
	data1, _ := os.ReadFile(path + ".1")
	if !strings.Contains(string(data1), got[0].Host) {
		t.Error("the oldest record is not in the rotated file")
	}
}

// TestRotationBlocked checks that a rename that fails loses no record. On
// Windows, an open handle of one of the files stops the rename. A folder
// that is not empty at the target does the same on each system.
func TestRotationBlocked(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	const limit = 2000
	l := openTest(t, Options{Path: path, MaxBytes: limit})
	block := filepath.Join(path+".1", "x")
	if err := os.MkdirAll(block, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(i int) {
		l.Write(Record{Sandbox: "box", Host: fmt.Sprintf("h%03d.example", i), Decision: "allow"})
	}
	size := func() int64 {
		t.Helper()
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return fi.Size()
	}
	n := 0
	for ; size() <= limit; n++ {
		if n == 100 {
			t.Fatal("the log lost the records over the limit")
		}
		write(n)
	}
	// The rotation works again: no record is missing.
	if err := os.RemoveAll(path + ".1"); err != nil {
		t.Fatal(err)
	}
	write(n)
	n++
	if s := size(); s > limit {
		t.Errorf("size %d after the rotation", s)
	}
	got, err := l.Query(Query{Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != n {
		t.Fatalf("%d records, want %d", len(got), n)
	}
	for i, r := range got {
		if want := fmt.Sprintf("h%03d.example", i); r.Host != want {
			t.Fatalf("record %d is %s, want %s", i, r.Host, want)
		}
	}

	// A rotation that never works does not fill the disk.
	if err := os.RemoveAll(path + ".1"); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(block, 0o700); err != nil {
		t.Fatal(err)
	}
	for i := range 200 {
		write(i)
	}
	if s := size(); s <= limit || s > 2*limit {
		t.Errorf("size %d, want more than %d and at most %d", s, limit, 2*limit)
	}
}

func TestReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	l, err := Open(Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	l.Write(Record{Sandbox: "box", Host: "a.example", Decision: "allow"})
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}
	l.Write(Record{Sandbox: "box", Host: "after-close.example", Decision: "allow"}) // Ignored.

	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	l2 := openTest(t, Options{Path: path})
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	checkPrivate(t, fi)
	l2.Write(Record{Sandbox: "box", Host: "b.example", Decision: "deny"})
	got, err := l2.Query(Query{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Host != "a.example" || got[1].Host != "b.example" {
		t.Errorf("records %+v", got)
	}
	// Query still works after Close.
	if got, err := l.Query(Query{}); err != nil || len(got) != 2 {
		t.Errorf("Query after Close: %d, %v", len(got), err)
	}
}

func TestDamagedLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	good, _ := json.Marshal(Record{Sandbox: "box", Host: "good.example", Decision: "allow"})
	content := "not json\n" + string(good) + "\n" + strings.Repeat("x", 200000) + "\n{\"sandbox\":\"box\"\n" + string(good) + "\n{\"partial"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	l := openTest(t, Options{Path: path})
	got, err := l.Query(Query{Sandbox: "box"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("%d records, want 2: %+v", len(got), got)
	}
}

func TestFieldLimits(t *testing.T) {
	l := openTest(t, Options{})
	long := strings.Repeat("é", 5000)
	l.Write(Record{Sandbox: "box", Host: long, Path: "/" + long, Reason: long, Method: long, Decision: "deny", RuleID: "r"})
	l.Write(Record{Sandbox: "box", Host: "bad\xffutf8", Decision: "deny"})
	got, err := l.Query(Query{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("%d records", len(got))
	}
	r := got[0]
	if len(r.Host) > maxHost || len(r.Path) > maxPath || len(r.Reason) > maxReason || len(r.Method) > maxMethod {
		t.Errorf("lengths %d %d %d %d", len(r.Host), len(r.Path), len(r.Reason), len(r.Method))
	}
	if strings.ContainsRune(r.Host, '�') {
		t.Error("the cut broke a rune")
	}
	if got[1].Host != "bad�utf8" {
		t.Errorf("host %q", got[1].Host)
	}
}

func TestConcurrentWrites(t *testing.T) {
	bus := events.NewBus(10)
	l := openTest(t, Options{Bus: bus, MaxBytes: 50000})
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 200 {
				l.Write(Record{Sandbox: fmt.Sprintf("s%d", g), Host: fmt.Sprintf("h%d.example", i), Decision: "allow"})
				if i%50 == 0 {
					if _, err := l.Query(Query{Sandbox: "s1"}); err != nil {
						t.Error(err)
					}
				}
			}
		}()
	}
	wg.Wait()
	got, err := l.Query(Query{Limit: 100000})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) == 0 {
		t.Fatal("no records")
	}
	// Each line is a full record.
	for _, r := range got {
		if r.Sandbox == "" || r.Host == "" {
			t.Fatalf("damaged record %+v", r)
		}
	}
}

func TestOpenErrors(t *testing.T) {
	if _, err := Open(Options{}); err == nil {
		t.Error("Open with no path")
	}
	dir := t.TempDir()
	if _, err := Open(Options{Path: dir}); err == nil {
		t.Error("Open of a folder")
	}
}

// FuzzQuery checks that a damaged log file never makes Query panic.
func FuzzQuery(f *testing.F) {
	good, _ := json.Marshal(Record{Sandbox: "box", Host: "a.example", Decision: "allow", Time: time.Unix(1, 0).UTC()})
	f.Add(append(good, '\n'))
	f.Add([]byte("{\"sandbox\":\"box\",\"time\":\"bad\"}\n{}\n\n\n"))
	f.Add([]byte("{\"sandbox\":\"box\",\"decision\":\"allow\",\"port\":99999999}\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		path := filepath.Join(t.TempDir(), "audit.jsonl")
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		l, err := Open(Options{Path: path})
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		got, err := l.Query(Query{Sandbox: "box", Limit: 3})
		if err != nil {
			t.Fatal(err)
		}
		if len(got) > 3 {
			t.Fatalf("%d records, limit 3", len(got))
		}
		for _, r := range got {
			if r.Sandbox != "box" {
				t.Fatalf("filter failed: %+v", r)
			}
		}
	})
}

// An MCP call record keeps its MCP fields through the log, with the JSON
// names of the API, and the log limits their length. A network record has
// no MCP keys.
func TestMCPRecord(t *testing.T) {
	if PathMCP != "mcp" || PathHostPort != "host-port" || KindMCPCall != "mcp-call" {
		t.Fatalf("values %q %q %q", PathMCP, PathHostPort, KindMCPCall)
	}
	l := openTest(t, Options{})
	l.Write(Record{Sandbox: "box", Host: "github", PathType: PathMCP, Kind: KindMCPCall, Decision: "allow", RuleID: "mcp:global/github",
		MCPServer: "github", MCPTool: "create_issue", MCPMethod: "tools/call"})
	l.Write(Record{Sandbox: "box", Host: "x", PathType: PathMCP, Kind: KindMCPCall, Decision: "deny", RuleID: "mcp:tool-denied",
		MCPServer: strings.Repeat("s", 500), MCPTool: strings.Repeat("t", 500), MCPMethod: strings.Repeat("m", 500)})
	l.Write(Record{Sandbox: "box", Host: "example.com", PathType: PathHostPort, Decision: "allow", RuleID: "r"})
	got, err := l.Query(Query{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("%d records", len(got))
	}
	if r := got[0]; r.MCPServer != "github" || r.MCPTool != "create_issue" || r.MCPMethod != "tools/call" || r.Kind != KindMCPCall {
		t.Errorf("MCP record %+v", r)
	}
	if r := got[1]; len(r.MCPServer) > maxShort || len(r.MCPTool) > maxShort || len(r.MCPMethod) > maxShort {
		t.Errorf("lengths %d %d %d", len(r.MCPServer), len(r.MCPTool), len(r.MCPMethod))
	}
	b, err := json.Marshal(got[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"path_type":"mcp"`, `"kind":"mcp-call"`, `"mcp_server":"github"`, `"mcp_tool":"create_issue"`, `"mcp_method":"tools/call"`} {
		if !bytes.Contains(b, []byte(key)) {
			t.Errorf("%s does not have %s", b, key)
		}
	}
	if b, _ := json.Marshal(got[2]); bytes.Contains(b, []byte("mcp_")) || !bytes.Contains(b, []byte(`"path_type":"host-port"`)) {
		t.Errorf("host port record %s", b)
	}
}

// A crash of the computer or a full disk can cut the last line of the
// file. The first record after the next start must not continue that line,
// because then both are lost.
func TestCutLastLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	l, err := Open(Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	l.Write(Record{Sandbox: "box", Host: "a.example", Decision: "allow"})
	l.Write(Record{Sandbox: "box", Host: "cut.example", Decision: "deny"})
	l.Close()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, fi.Size()-10); err != nil {
		t.Fatal(err)
	}

	l = openTest(t, Options{Path: path})
	l.Write(Record{Sandbox: "box", Host: "b.example", Decision: "deny"})
	l.Write(Record{Sandbox: "box", Host: "c.example", Decision: "deny"})
	got, err := l.Query(Query{})
	if err != nil {
		t.Fatal(err)
	}
	var hosts []string
	for _, r := range got {
		hosts = append(hosts, r.Host)
	}
	if want := []string{"a.example", "b.example", "c.example"}; !slices.Equal(hosts, want) {
		t.Errorf("hosts %q, want %q", hosts, want)
	}
	// A file that ends with a newline gets no empty line.
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if n := bytes.Count(data, []byte("\n")); n != 4 {
		t.Errorf("%d lines, want 4:\n%s", n, data)
	}
	if st := l.Status(); st != (Status{}) {
		t.Errorf("status %+v, want no lost record", st)
	}
}

// A record that the log cannot write is lost. The log counts it, tells
// about it one time in the daemon log, and writes again when it can.
func TestLostRecords(t *testing.T) {
	var out bytes.Buffer
	dir := filepath.Join(t.TempDir(), "state")
	path := filepath.Join(dir, "audit.jsonl")
	l := openTest(t, Options{Path: path, Logger: slog.New(slog.NewTextHandler(&out, nil))})
	rec := Record{Sandbox: "box", Host: "a.example", Decision: "allow"}
	l.Write(rec)

	// The write to the open file fails, and the file does not open again.
	ro, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	l.impl.f.Close()
	l.impl.f, l.impl.w = ro, bufio.NewWriter(ro)
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	for range 5 {
		l.Write(rec)
	}
	st := l.Status()
	if st.Lost != 5 || !st.Failing || st.Error == "" || st.LastLost.Before(start.Add(-time.Second)) {
		t.Errorf("status %+v, want 5 lost records and an error", st)
	}
	if n := strings.Count(out.String(), "cannot write the network log"); n != 1 {
		t.Errorf("%d lines in the daemon log, want 1:\n%s", n, out.String())
	}

	// The writes work again.
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	l.Write(rec)
	st = l.Status()
	if st.Lost != 5 || st.Failing || st.Error == "" {
		t.Errorf("status %+v, want 5 lost records and no failure now", st)
	}
	l.impl.mu.Lock()
	l.impl.warned = l.impl.warned.Add(-2 * warnEvery)
	l.impl.mu.Unlock()
	l.Write(rec)
	if s := out.String(); !strings.Contains(s, "works again") || !strings.Contains(s, "lost=5") {
		t.Errorf("the daemon log does not tell that the writes work again:\n%s", s)
	}
	if got, err := l.Query(Query{}); err != nil || len(got) != 2 {
		t.Errorf("%d records, %v, want 2", len(got), err)
	}
}
