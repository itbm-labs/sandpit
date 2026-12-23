package sinks

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/events"
)

// rec returns a record whose JSON has the sequence number n.
func rec(n int64) Record {
	return Record{Seq: n, Type: events.TypeOperation, JSON: []byte(fmt.Sprintf(`{"seq":%d}`, n))}
}

// readLines returns the lines of a file.
func readLines(t *testing.T, path string) []string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(b) == 0 {
		return nil
	}
	if b[len(b)-1] != '\n' {
		t.Errorf("%s does not end with a line break: %q", path, b)
	}
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

func newTestJSONL(t *testing.T, path string) *jsonlSender {
	t.Helper()
	s, err := newJSONL(Spec{EventSink: config.EventSink{Name: "a", Type: config.SinkJSONL, Path: path}})
	if err != nil {
		t.Fatal(err)
	}
	j := s.(*jsonlSender)
	t.Cleanup(func() { j.Close() })
	return j
}

func TestJSONLWritesLines(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sub", "events.jsonl")
	j := newTestJSONL(t, path)
	n, err := j.Send(context.Background(), []Record{rec(1), rec(2)})
	if n != 2 || err != nil {
		t.Fatalf("Send() = %d, %v", n, err)
	}
	if _, err := j.Send(context.Background(), []Record{rec(3)}); err != nil {
		t.Fatal(err)
	}
	got := readLines(t, path)
	want := []string{`{"seq":1}`, `{"seq":2}`, `{"seq":3}`}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("lines %q, want %q", got, want)
	}
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Errorf("file mode %v, want 0600", fi.Mode().Perm())
		}
		di, err := os.Stat(filepath.Dir(path))
		if err != nil {
			t.Fatal(err)
		}
		if di.Mode().Perm() != 0o700 {
			t.Errorf("folder mode %v, want 0700", di.Mode().Perm())
		}
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	if err := j.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}
}

func TestJSONLNeedsAbsolutePath(t *testing.T) {
	if _, err := newJSONL(Spec{EventSink: config.EventSink{Name: "a", Type: config.SinkJSONL, Path: "events.jsonl"}}); err == nil {
		t.Error("newJSONL() with a relative path did not fail")
	}
}

func TestJSONLRotation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "events.jsonl")
	j := newTestJSONL(t, path)
	j.max = 40 // Four records of 10 bytes with the line break.
	var batch []Record
	for i := int64(1); i <= 6; i++ {
		batch = append(batch, rec(i)) // {"seq":N} is 9 bytes.
	}
	if n, err := j.Send(context.Background(), batch); n != 6 || err != nil {
		t.Fatalf("Send() = %d, %v", n, err)
	}
	old := readLines(t, path+".1")
	cur := readLines(t, path)
	if len(old) != 4 || old[0] != `{"seq":1}` || old[3] != `{"seq":4}` {
		t.Errorf("rotated file %q", old)
	}
	if len(cur) != 2 || cur[0] != `{"seq":5}` {
		t.Errorf("current file %q", cur)
	}
	// The next rotation replaces the old file.
	if _, err := j.Send(context.Background(), []Record{rec(7), rec(8), rec(9)}); err != nil {
		t.Fatal(err)
	}
	old = readLines(t, path+".1")
	cur = readLines(t, path)
	if len(old) != 4 || old[0] != `{"seq":5}` || len(cur) != 1 || cur[0] != `{"seq":9}` {
		t.Errorf("after the second rotation: old %q, current %q", old, cur)
	}
	// A record larger than the limit goes into an empty file.
	big := Record{JSON: []byte(`{"seq":"` + strings.Repeat("x", 50) + `"}`)}
	if _, err := j.Send(context.Background(), []Record{big}); err != nil {
		t.Fatal(err)
	}
	if cur := readLines(t, path); len(cur) != 1 || cur[0] != string(big.JSON) {
		t.Errorf("current file %q", cur)
	}
}

func TestJSONLRotationKeepsMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no Unix file modes")
	}
	path := filepath.Join(t.TempDir(), "events.jsonl")
	j := newTestJSONL(t, path)
	j.max = 20
	if _, err := j.Send(context.Background(), []Record{rec(1)}); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := j.Send(context.Background(), []Record{rec(2), rec(3)}); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o640 {
		t.Errorf("mode of the new file %v, want 0640", fi.Mode().Perm())
	}
}

// Another program renames the file, as logrotate does.
func TestJSONLExternalRotation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "events.jsonl")
	j := newTestJSONL(t, path)
	if _, err := j.Send(context.Background(), []Record{rec(1)}); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		// Windows cannot rename an open file.
		j.drop()
	}
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	if _, err := j.Send(context.Background(), []Record{rec(2)}); err != nil {
		t.Fatal(err)
	}
	if got := readLines(t, path); len(got) != 1 || got[0] != `{"seq":2}` {
		t.Errorf("new file %q", got)
	}
	if got := readLines(t, path+".old"); len(got) != 1 || got[0] != `{"seq":1}` {
		t.Errorf("moved file %q", got)
	}
	// A removed file is made again.
	j.drop()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := j.Send(context.Background(), []Record{rec(3)}); err != nil {
		t.Fatal(err)
	}
	if got := readLines(t, path); len(got) != 1 || got[0] != `{"seq":3}` {
		t.Errorf("file after remove %q", got)
	}
}

// A file that does not end with a line break, for example after a write
// that failed, gets one before the next record.
func TestJSONLAddsMissingLineBreak(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	if err := os.WriteFile(path, []byte(`{"seq":1}`+"\n"+`{"se`), 0o600); err != nil {
		t.Fatal(err)
	}
	j := newTestJSONL(t, path)
	if _, err := j.Send(context.Background(), []Record{rec(2)}); err != nil {
		t.Fatal(err)
	}
	got := readLines(t, path)
	if len(got) != 3 || got[1] != `{"se` || got[2] != `{"seq":2}` {
		t.Errorf("lines %q", got)
	}
	if _, err := j.Send(context.Background(), []Record{rec(3)}); err != nil {
		t.Fatal(err)
	}
	if got := readLines(t, path); len(got) != 4 {
		t.Errorf("lines %q", got)
	}
}

func TestJSONLNotRegularFile(t *testing.T) {
	dir := t.TempDir()
	j := newTestJSONL(t, dir)
	if _, err := j.Send(context.Background(), []Record{rec(1)}); err == nil {
		t.Error("Send() to a folder did not fail")
	}
	// A path under a regular file cannot be made.
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	j = newTestJSONL(t, filepath.Join(file, "events.jsonl"))
	if _, err := j.Send(context.Background(), []Record{rec(1)}); err == nil {
		t.Error("Send() under a file did not fail")
	}
}

// A named pipe with no reader gives an error at once. An open for write
// would wait for a reader, and the worker could not stop.
func TestJSONLNamedPipe(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no named pipes in the file system on Windows")
	}
	mkfifo, err := exec.LookPath("mkfifo")
	if err != nil {
		t.Skip("no mkfifo program")
	}
	path := filepath.Join(t.TempDir(), "events.jsonl")
	if out, err := exec.Command(mkfifo, path).CombinedOutput(); err != nil {
		t.Skipf("mkfifo: %v: %s", err, out)
	}
	j := newTestJSONL(t, path)
	done := make(chan error, 1)
	go func() {
		_, err := j.Send(context.Background(), []Record{rec(1)})
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Error("Send() to a named pipe did not fail")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Send() to a named pipe with no reader did not return")
	}
}

// The manager writes the records of the bus to a real file.
func TestManagerJSONL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	bus := events.NewBus(100)
	m, err := New(Options{Bus: bus, timing: fastTiming(time.Now)})
	if err != nil {
		t.Fatal(err)
	}
	m.Apply([]Spec{{EventSink: config.EventSink{Name: "local", Type: config.SinkJSONL, Path: path}}})
	bus.Publish(events.Event{Type: events.TypeOAuthBrowser, Sandbox: "box", Data: events.OAuthBrowser{
		Sandbox: "box", Decision: events.OAuthBrowserNotOpened, Host: "login.example.com", Path: "/a", Login: true,
		URL: "https://login.example.com/a?state=SECRET",
	}})
	bus.Alert("", events.Alert{Kind: events.AlertDiskLimit, Message: "full"})
	waitFor(t, "two records", func() bool { return status(t, m, "local").Delivered == 2 })
	m.Close(context.Background())
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var types []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if strings.Contains(sc.Text(), "SECRET") {
			t.Errorf("the file has the URL: %s", sc.Text())
		}
		var rec struct {
			Seq  int64           `json:"seq"`
			Type string          `json:"type"`
			Data json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(sc.Bytes(), &rec); err != nil {
			t.Fatalf("line %q: %v", sc.Text(), err)
		}
		types = append(types, rec.Type)
	}
	if strings.Join(types, ",") != "oauth.browser,alert" {
		t.Errorf("types %v", types)
	}
}
