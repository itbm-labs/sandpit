package vmm

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/overlay"
	"github.com/itbm-labs/sandpit/internal/userns"
)

// runExportHere runs "export" in this process with the arguments, and
// returns the exit code, the standard output and the counts.
func runExportHere(t *testing.T, args ...string) (int, []byte, *overlay.LayerStats) {
	t.Helper()
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	statsR, statsW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	// The command closes the file descriptor of the counts, so it gets a
	// copy.
	fd, err := unix.Dup(int(statsW.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	statsW.Close()
	got := make(chan []byte, 1)
	go func() {
		b, _ := io.ReadAll(outR)
		outR.Close()
		got <- b
	}()
	old := os.Stdout
	os.Stdout = outW
	code := Main(append([]string{"export", "--stats-fd=" + strconv.Itoa(fd)}, args...))
	os.Stdout = old
	outW.Close()
	out := <-got
	if code != 0 {
		unix.Close(fd)
	}
	data, _ := io.ReadAll(statsR)
	statsR.Close()
	if len(data) == 0 {
		return code, out, nil
	}
	var st overlay.LayerStats
	if err := json.Unmarshal(data, &st); err != nil {
		t.Fatalf("the counts %q: %v", data, err)
	}
	return code, out, &st
}

// TestExportCommand runs "export" in this process. With no sync variable,
// it does not wait for a user namespace.
func TestExportCommand(t *testing.T) {
	upper := t.TempDir()
	if err := os.Mkdir(filepath.Join(upper, "d"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(upper, "d", "f"), []byte("data"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(upper, "skip"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(upper, ".wh.odd"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	plan, err := json.Marshal(userns.Plan{HostUID: os.Getuid(), HostGID: os.Getgid()})
	if err != nil {
		t.Fatal(err)
	}
	code, out, st := runExportHere(t, "--src="+upper, "--plan="+string(plan), "--userxattr", "--exclude=/skip")
	if code != 0 {
		t.Fatalf("export gave exit code %d", code)
	}
	var names []string
	tr := tar.NewReader(bytes.NewReader(out))
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, hdr.Name)
		if hdr.Uid != os.Getuid() {
			t.Errorf("%s: owner %d", hdr.Name, hdr.Uid)
		}
	}
	if want := []string{"d/", "d/f"}; !reflect.DeepEqual(names, want) {
		t.Errorf("entries %q, want %q", names, want)
	}
	if st == nil || st.Entries != 2 || st.Bytes != int64(len(out)) || !reflect.DeepEqual(st.Skipped, []string{".wh.odd"}) {
		t.Errorf("counts = %+v, %d bytes", st, len(out))
	}

	// The limits and a redirect give their own exit codes.
	if code, _, st := runExportHere(t, "--src="+upper, "--plan="+string(plan), "--userxattr", "--max-entries=1"); code != exitExportLimit || st != nil {
		t.Errorf("export over the entry limit: exit code %d, counts %+v", code, st)
	}
	if code, _, _ := runExportHere(t, "--src="+upper, "--plan="+string(plan), "--userxattr", "--max-bytes=512"); code != exitExportLimit {
		t.Errorf("export over the byte limit: exit code %d", code)
	}
	if err := unix.Setxattr(filepath.Join(upper, "d"), "user.overlay.redirect", []byte("/x"), 0); err != nil {
		t.Skipf("set a user attribute: %v", err)
	}
	if code, _, _ := runExportHere(t, "--src="+upper, "--plan="+string(plan), "--userxattr"); code != exitExportRedirect {
		t.Errorf("export with a redirect: exit code %d", code)
	}
	if code, _, _ := runExportHere(t, "--src="+upper, "--plan="+string(plan)); code != 0 {
		t.Errorf("export that reads the trusted attributes: exit code %d", code)
	}
	if code, _, _ := runExportHere(t, "--src=relative", "--plan="+string(plan)); code != 1 {
		t.Errorf("export of a relative path: exit code %d", code)
	}
	if code, _, _ := runExportHere(t, "--src="+upper, "--plan={"); code != 1 {
		t.Errorf("export with a bad plan: exit code %d", code)
	}
}

func TestExportUsage(t *testing.T) {
	for _, args := range [][]string{
		{"export"},
		{"export", "--src=/a"},
		{"export", "--plan={}"},
		{"export", "--src=/a", "--plan={}", "extra"},
		{"export", "--src=/a", "--plan={}", "--stats-fd=1"},
		{"export", "--src=/a", "--plan={}", "--bogus"},
	} {
		if code := Main(args); code != 2 {
			t.Errorf("%q gave exit code %d, want 2", args, code)
		}
	}
}
