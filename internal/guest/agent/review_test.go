//go:build linux

package agent

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/overlay"
)

// sha256Hex returns the hex SHA-256 of s.
func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// reviewGuest starts a guest agent in review mode. The upper layer is a
// plain folder at guestproto.ReviewUpperDir in the test root, with no
// overlay. It returns the guest and the real path of the upper folder.
func reviewGuest(t *testing.T, userXattr bool) (*testGuest, string) {
	t.Helper()
	g := startGuest(t, guestproto.Config{Review: &guestproto.ReviewConfig{
		Path:      "/work",
		Upper:     guestproto.ReviewUpperDir,
		UserXattr: userXattr,
	}}, nil)
	upper := filepath.Join(g.root, guestproto.ReviewUpperDir)
	if err := os.MkdirAll(upper, 0o755); err != nil {
		t.Fatal(err)
	}
	return g, upper
}

// reviewBatches runs guestproto.OpReviewList and reads the batches up to
// the last one. It checks that nothing comes after the last batch.
func reviewBatches(t *testing.T, g *testGuest) []guestproto.ReviewBatch {
	t.Helper()
	st, _, err := g.client.Stream(guestproto.Request{Op: guestproto.OpReviewList})
	if err != nil {
		t.Fatalf("review.list: %v", err)
	}
	defer st.Close()
	var out []guestproto.ReviewBatch
	for {
		b, err := guestproto.ReadReviewBatch(st)
		if err != nil {
			t.Fatalf("batch %d: %v", len(out), err)
		}
		out = append(out, b)
		if b.Done {
			break
		}
	}
	_ = st.SetReadDeadline(time.Now().Add(10 * time.Second))
	if n, err := st.Read(make([]byte, 1)); n != 0 || !errors.Is(err, io.EOF) {
		t.Errorf("after the last batch: %d bytes, %v; want the end of the stream", n, err)
	}
	return out
}

// reviewEntries returns the entries of all batches.
func reviewEntries(batches []guestproto.ReviewBatch) []guestproto.ReviewEntry {
	var out []guestproto.ReviewEntry
	for _, b := range batches {
		out = append(out, b.Entries...)
	}
	return out
}

// reviewItem is the part of a guestproto.ReviewEntry that the tests
// compare.
type reviewItem struct {
	Path, Type string
	Mode       uint32
	Size       int64
	SHA256     string
	Link       string
	Opaque     bool
}

// reviewItems converts entries to reviewItems. It checks the fields that
// change from one run to the next. A symbolic link has no mode.
func reviewItems(t *testing.T, entries []guestproto.ReviewEntry) []reviewItem {
	t.Helper()
	out := make([]reviewItem, len(entries))
	for i, e := range entries {
		if e.Since <= 0 {
			t.Errorf("%s: no time in Since", e.Path)
		}
		if e.Redirect || e.RawName {
			t.Errorf("%s: unexpected flags %+v", e.Path, e)
		}
		out[i] = reviewItem{e.Path, e.Type, e.Mode, e.Size, e.SHA256, e.Link, e.Opaque}
		if e.Type == guestproto.ReviewSymlink || e.Type == guestproto.ReviewWhiteout {
			out[i].Mode = 0
		}
	}
	return out
}

// reviewGetData runs guestproto.OpReviewGet and returns all the bytes of
// the stream.
func reviewGetData(t *testing.T, g *testGuest, paths ...string) []byte {
	t.Helper()
	st, _, err := g.client.Stream(guestproto.Request{Op: guestproto.OpReviewGet, Paths: paths})
	if err != nil {
		t.Fatalf("review.get: %v", err)
	}
	defer st.Close()
	_ = st.SetReadDeadline(time.Now().Add(30 * time.Second))
	data, err := io.ReadAll(io.LimitReader(st, 64<<20))
	if err != nil {
		t.Fatalf("read the tar stream: %v", err)
	}
	return data
}

// tarItem is one entry of a tar stream.
type tarItem struct {
	Name     string
	Typeflag byte
	Mode     int64
	Link     string
	Body     string
}

// readTarItems reads a complete tar stream.
func readTarItems(t *testing.T, data []byte) []tarItem {
	t.Helper()
	var out []tarItem
	tr := tar.NewReader(bytes.NewReader(data))
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatalf("tar entry %d: %v", len(out), err)
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, tarItem{hdr.Name, hdr.Typeflag, hdr.Mode, hdr.Linkname, string(body)})
	}
}

// waitLog waits until the agent log has s.
func waitLog(t *testing.T, g *testGuest, s string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(g.log.String(), s) {
		if time.Now().After(deadline) {
			t.Fatalf("no log line with %q:\n%s", s, g.log.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// makeUpperTree writes a small tree into the upper folder.
func makeUpperTree(t *testing.T, upper string) {
	t.Helper()
	writeTestFile(t, filepath.Join(upper, "a.txt"), "alpha\n", 0o644)
	writeTestFile(t, filepath.Join(upper, "dir/b.sh"), "#!/bin/sh\n", 0o755)
	if err := os.Mkdir(filepath.Join(upper, "empty"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("a.txt", filepath.Join(upper, "link")); err != nil {
		t.Fatal(err)
	}
	for p, mode := range map[string]os.FileMode{"a.txt": 0o644, "dir": 0o755, "dir/b.sh": 0o755, "empty": 0o750} {
		if err := os.Chmod(filepath.Join(upper, p), mode); err != nil {
			t.Fatal(err)
		}
	}
}

// The agent lists the review feature in its hello answer, also when the
// sandbox is not in review mode.
func TestReviewFeature(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	resp := g.call(guestproto.Request{Op: guestproto.OpHello})
	for _, f := range []string{guestproto.FeatureReview, guestproto.FeatureReviewScan} {
		if !slices.Contains(resp.Features, f) {
			t.Errorf("no feature %q in %q", f, resp.Features)
		}
	}
}

// A sandbox that is not in review mode refuses both calls before the OK
// answer.
func TestReviewNotReviewMode(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	for _, req := range []guestproto.Request{
		{Op: guestproto.OpReviewList},
		{Op: guestproto.OpReviewBoot},
		{Op: guestproto.OpReviewGet, Paths: []string{"a.txt"}},
	} {
		_, _, err := g.client.Stream(req)
		if err == nil || !strings.Contains(err.Error(), "this sandbox is not in review mode") {
			t.Errorf("%s: %v", req.Op, err)
		}
	}
}

// The list of a plain upper folder: a folder comes before its entries, and
// the names come in byte order. As root, the list also has a whiteout and
// an opaque folder with "trusted.overlay." attributes.
func TestReviewList(t *testing.T) {
	g, upper := reviewGuest(t, false)
	makeUpperTree(t, upper)
	want := []reviewItem{
		{Path: "a.txt", Type: guestproto.ReviewFile, Mode: 0o644, Size: 6, SHA256: sha256Hex("alpha\n")},
		{Path: "dir", Type: guestproto.ReviewDirectory, Mode: 0o755},
		{Path: "dir/b.sh", Type: guestproto.ReviewFile, Mode: 0o755, Size: 10, SHA256: sha256Hex("#!/bin/sh\n")},
		{Path: "empty", Type: guestproto.ReviewDirectory, Mode: 0o750},
		{Path: "link", Type: guestproto.ReviewSymlink, Link: "a.txt"},
	}
	if os.Geteuid() == 0 {
		if err := unix.Mknod(filepath.Join(upper, "gone"), unix.S_IFCHR, 0); err != nil {
			t.Fatal(err)
		}
		want = append(want, reviewItem{Path: "gone", Type: guestproto.ReviewWhiteout})
		if err := unix.Setxattr(filepath.Join(upper, "empty"), "trusted.overlay.opaque", []byte("y"), 0); err == nil {
			want[3].Opaque = true
		} else {
			t.Logf("no trusted attributes on this file system: %v", err)
		}
		slices.SortFunc(want, func(a, b reviewItem) int { return strings.Compare(a.Path, b.Path) })
	}
	batches := reviewBatches(t, g)
	if len(batches) != 1 || !batches[0].Done || batches[0].Truncated {
		t.Fatalf("batches %+v", batches)
	}
	if got := reviewItems(t, reviewEntries(batches)); !slices.Equal(got, want) {
		t.Fatalf("entries:\n%+v\nwant:\n%+v", got, want)
	}
}

// A list with no SHA-256 for the scans of the daemon, and the list of stage
// 0.
func TestReviewScanAndBoot(t *testing.T) {
	g, upper := reviewGuest(t, false)
	makeUpperTree(t, upper)
	read := func(req guestproto.Request) ([]guestproto.ReviewEntry, error) {
		st, _, err := g.client.Stream(req)
		if err != nil {
			return nil, err
		}
		defer st.Close()
		b, err := guestproto.ReadReviewBatch(st)
		if err != nil || !b.Done {
			t.Fatalf("%s: done %v, %v", req.Op, b.Done, err)
		}
		return b.Entries, nil
	}
	list, err := read(guestproto.Request{Op: guestproto.OpReviewList, NoHash: true})
	if err != nil || len(list) != 5 {
		t.Fatalf("the scan: %d entries, %v", len(list), err)
	}
	for _, e := range list {
		if e.SHA256 != "" || e.Since <= 0 {
			t.Errorf("the scan has %+v", e)
		}
	}
	if _, err := read(guestproto.Request{Op: guestproto.OpReviewBoot}); err == nil || !strings.Contains(err.Error(), "has no list") {
		t.Errorf("no list of stage 0: %v", err)
	}
	if err := overlay.WriteBootList(t.Context(), upper, filepath.Join(g.root, guestproto.ReviewDir), guestproto.ReviewBootName, false); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(upper, "later"), "x", 0o644)
	boot, err := read(guestproto.Request{Op: guestproto.OpReviewBoot})
	if err != nil || !slices.Equal(boot, list) {
		t.Errorf("the list of stage 0: %+v, %v; want %+v", boot, err, list)
	}
}

// With UserXattr, the agent reads the "user.overlay." attributes, as for
// the overlay of the gVisor helper, and ignores the "trusted.overlay."
// attributes.
func TestReviewListUserXattr(t *testing.T) {
	g, upper := reviewGuest(t, true)
	for _, d := range []string{"user", "trusted"} {
		if err := os.Mkdir(filepath.Join(upper, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := unix.Setxattr(filepath.Join(upper, "user"), "user.overlay.opaque", []byte("y"), 0); err != nil {
		t.Skipf("no user attributes on this file system: %v", err)
	}
	if os.Geteuid() == 0 {
		if err := unix.Setxattr(filepath.Join(upper, "trusted"), "trusted.overlay.opaque", []byte("y"), 0); err != nil {
			t.Logf("no trusted attributes on this file system: %v", err)
		}
	}
	got := reviewItems(t, reviewEntries(reviewBatches(t, g)))
	want := []reviewItem{
		{Path: "trusted", Type: guestproto.ReviewDirectory, Mode: 0o755},
		{Path: "user", Type: guestproto.ReviewDirectory, Mode: 0o755, Opaque: true},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("entries:\n%+v\nwant:\n%+v", got, want)
	}
}

// An empty upper layer gives one empty last batch.
func TestReviewListEmpty(t *testing.T) {
	g, _ := reviewGuest(t, false)
	batches := reviewBatches(t, g)
	if len(batches) != 1 || len(batches[0].Entries) != 0 || !batches[0].Done || batches[0].Truncated {
		t.Fatalf("batches %+v", batches)
	}
}

// A long list comes in batches of at most guestproto.MaxReviewBatch
// entries. Only the last batch has Done.
func TestReviewListBatches(t *testing.T) {
	g, upper := reviewGuest(t, false)
	const files = 2*guestproto.MaxReviewBatch + 100
	for i := range files {
		writeTestFile(t, filepath.Join(upper, "many", fmt.Sprintf("f%05d", i)), "x", 0o644)
	}
	batches := reviewBatches(t, g)
	if len(batches) != 3 {
		t.Fatalf("%d batches; want 3", len(batches))
	}
	for i, b := range batches {
		if len(b.Entries) > guestproto.MaxReviewBatch || b.Done != (i == len(batches)-1) || b.Truncated {
			t.Errorf("batch %d: %d entries, done %v, truncated %v", i, len(b.Entries), b.Done, b.Truncated)
		}
	}
	entries := reviewEntries(batches)
	if len(entries) != files+1 || entries[0].Path != "many" || entries[files].Path != fmt.Sprintf("many/f%05d", files-1) {
		t.Fatalf("%d entries; want %d", len(entries), files+1)
	}
}

// The list stops at the limit, and the last batch has Truncated.
func TestReviewListTruncated(t *testing.T) {
	old := reviewMaxEntries
	reviewMaxEntries = 3
	t.Cleanup(func() { reviewMaxEntries = old })
	g, upper := reviewGuest(t, false)
	for _, n := range []string{"a", "b", "c", "d", "e"} {
		writeTestFile(t, filepath.Join(upper, n), n, 0o644)
	}
	batches := reviewBatches(t, g)
	last := batches[len(batches)-1]
	entries := reviewEntries(batches)
	if !last.Done || !last.Truncated || len(entries) != 3 || entries[2].Path != "c" {
		t.Fatalf("batches %+v", batches)
	}
	waitLog(t, g, "review.list: the upper layer has more than 3 entries")
}

// When the daemon closes the stream before the end of the list, the agent
// stops the list. The daemon reads no more, so the agent cannot write all
// the batches: its write waits until the stream closes.
func TestReviewListClosed(t *testing.T) {
	g, upper := reviewGuest(t, false)
	for i := range 8000 {
		writeTestFile(t, filepath.Join(upper, "many", fmt.Sprintf("file-with-a-long-name-%05d", i)), "x", 0o644)
	}
	// With the smallest receive window, the guest can send less than
	// half of the list (more than 1 MiB) before the client reads.
	conn, err := net.Dial("unix", g.opts.listenPath)
	if err != nil {
		t.Fatal(err)
	}
	c, _, err := guestproto.NewClientWithConfig(conn, guestproto.ClientConfig{MaxStreamWindow: 256 << 10})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	st, _, err := c.Stream(guestproto.Request{Op: guestproto.OpReviewList})
	if err != nil {
		t.Fatal(err)
	}
	if b, err := guestproto.ReadReviewBatch(st); err != nil || b.Done {
		t.Fatalf("first batch: %v, done %v", err, b.Done)
	}
	st.Close()
	waitLog(t, g, "review.list: the stream closed before the end of the list")
	// The agent still answers.
	if got := reviewEntries(reviewBatches(t, g)); len(got) != 8001 {
		t.Fatalf("%d entries; want 8001", len(got))
	}
}

// The tar stream has the entries of the request in its sequence, with a
// "/" after the name of a folder.
func TestReviewGet(t *testing.T) {
	g, upper := reviewGuest(t, false)
	makeUpperTree(t, upper)
	got := readTarItems(t, reviewGetData(t, g, "dir/b.sh", "link", "dir", "a.txt", "empty"))
	want := []tarItem{
		{Name: "dir/b.sh", Typeflag: tar.TypeReg, Mode: 0o755, Body: "#!/bin/sh\n"},
		{Name: "link", Typeflag: tar.TypeSymlink, Mode: 0o777, Link: "a.txt"},
		{Name: "dir/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "a.txt", Typeflag: tar.TypeReg, Mode: 0o644, Body: "alpha\n"},
		{Name: "empty/", Typeflag: tar.TypeDir, Mode: 0o750},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("tar entries:\n%+v\nwant:\n%+v", got, want)
	}
	// No paths give an empty tar stream.
	if got := readTarItems(t, reviewGetData(t, g)); len(got) != 0 {
		t.Fatalf("tar entries %+v", got)
	}
}

// The agent checks the request and the upper layer before the OK answer.
// The errors do not quote the paths of the request.
func TestReviewGetErrors(t *testing.T) {
	many := make([]string, guestproto.MaxReviewGetPaths+1)
	for i := range many {
		many[i] = fmt.Sprintf("f%d", i)
	}
	for _, tc := range []struct {
		name  string
		upper string // "" is a folder, "file" a file, "none" no upper
		paths []string
		want  string
	}{
		{"too many paths", "", many, fmt.Sprintf("the request has %d paths; the limit is %d", len(many), guestproto.MaxReviewGetPaths)},
		{"parent", "", []string{"a.txt", "../secret-name"}, "path 1 of the request: "},
		{"absolute", "", []string{"/etc/secret-name"}, "path 0 of the request: "},
		{"no upper", "none", []string{"a.txt"}, "the upper layer of the review overlay is not at " + guestproto.ReviewUpperDir},
		{"upper is a file", "file", []string{"a.txt"}, "is not a folder"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, upper := reviewGuest(t, false)
			switch tc.upper {
			case "file":
				if err := os.Remove(upper); err != nil {
					t.Fatal(err)
				}
				writeTestFile(t, upper, "", 0o644)
			case "none":
				if err := os.Remove(upper); err != nil {
					t.Fatal(err)
				}
			}
			_, _, err := g.client.Stream(guestproto.Request{Op: guestproto.OpReviewGet, Paths: tc.paths})
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "secret-name") {
				t.Fatalf("got %v, want an error with %q", err, tc.want)
			}
			if tc.upper != "" {
				_, _, err := g.client.Stream(guestproto.Request{Op: guestproto.OpReviewList})
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("review.list: got %v, want an error with %q", err, tc.want)
				}
			}
		})
	}
}

// An entry that the agent cannot send ends the tar stream early, with no
// end marker, so the daemon refuses the stream.
func TestReviewGetEndsEarly(t *testing.T) {
	g, upper := reviewGuest(t, false)
	makeUpperTree(t, upper)
	cases := [][]string{{"a.txt", "missing.txt"}, {"link/b.sh"}}
	if os.Geteuid() == 0 {
		if err := unix.Mknod(filepath.Join(upper, "gone"), unix.S_IFCHR, 0); err != nil {
			t.Fatal(err)
		}
		cases = append(cases, []string{"a.txt", "gone"})
	}
	for _, paths := range cases {
		data := reviewGetData(t, g, paths...)
		tr := tar.NewReader(bytes.NewReader(data))
		n := 0
		var err error
		for ; err == nil; n++ {
			_, err = tr.Next()
		}
		// A complete stream ends with two zero blocks of 512 bytes.
		if len(data) >= 1024 && bytes.Equal(data[len(data)-1024:], make([]byte, 1024)) {
			t.Errorf("%q: the stream has an end marker", paths)
		}
		if paths[0] == "a.txt" && n < 2 {
			t.Errorf("%q: the stream does not have the first entry: %v", paths, err)
		}
	}
	waitLog(t, g, "review.get: ")
}

// The environment variable of the child process of TestReviewRealOverlay.
// The value is "trusted" or "userxattr".
const reviewChildEnv = "SANDPIT_TEST_REVIEW_CHILD"

// TestReviewRealOverlay mounts a real overlay as root, changes the merged
// view, and reads the upper layer with the guest calls. It runs in child
// processes with their own mount namespace, so no mount stays on the host.
func TestReviewRealOverlay(t *testing.T) {
	if mode := os.Getenv(reviewChildEnv); mode != "" {
		reviewRealOverlay(t, mode == "userxattr")
		return
	}
	if os.Geteuid() != 0 {
		t.Skip("an overlay mount needs root")
	}
	for _, mode := range []string{"trusted", "userxattr"} {
		t.Run(mode, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestReviewRealOverlay$", "-test.count=1", "-test.v")
			cmd.Env = append(os.Environ(), reviewChildEnv+"="+mode)
			cmd.SysProcAttr = &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWNS, Pdeathsig: syscall.SIGKILL}
			out, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			if err != nil && !errors.As(err, &exit) {
				t.Skipf("start the child in a new mount namespace: %v", err)
			}
			text := string(out)
			switch {
			case err == nil && strings.Contains(text, "--- PASS: TestReviewRealOverlay"):
			case err == nil && strings.Contains(text, "--- SKIP: TestReviewRealOverlay"):
				t.Skipf("the child skipped:\n%s", text)
			default:
				t.Fatalf("the child failed: %v\n%s", err, text)
			}
		})
	}
}

// reviewRealOverlay runs in the child process of TestReviewRealOverlay.
func reviewRealOverlay(t *testing.T, userXattr bool) {
	// No mount of this namespace goes to the namespace of the host.
	if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		t.Fatalf("make the mounts private: %v", err)
	}
	g, view := reviewGuest(t, userXattr)
	base := t.TempDir()
	lower, upper, work := filepath.Join(base, "lower"), filepath.Join(base, "upper"), filepath.Join(base, "work")
	writeTestFile(t, filepath.Join(lower, "keep.txt"), "keep\n", 0o644)
	writeTestFile(t, filepath.Join(lower, "change.txt"), "old\n", 0o644)
	writeTestFile(t, filepath.Join(lower, "gone.txt"), "gone\n", 0o644)
	writeTestFile(t, filepath.Join(lower, "dir/old.txt"), "old\n", 0o644)
	for _, d := range []string{upper, work} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	merged := filepath.Join(g.root, "work")
	if err := os.Mkdir(merged, 0o755); err != nil {
		t.Fatal(err)
	}
	fd, err := unix.Open(lower, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	opts := overlay.MountOptions(fd, upper, work, userXattr)
	err = unix.Mount("overlay", merged, "overlay", unix.MS_NOSUID|unix.MS_NODEV, opts)
	unix.Close(fd)
	if err != nil {
		t.Skipf("mount overlayfs with %q: %v", opts, err)
	}
	t.Cleanup(func() { _ = unix.Unmount(merged, unix.MNT_DETACH) })
	if err := unix.Mount(upper, view, "", unix.MS_BIND, ""); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Unmount(view, unix.MNT_DETACH) })
	if err := unix.Mount("", view, "", unix.MS_BIND|unix.MS_REMOUNT|unix.MS_RDONLY, ""); err != nil {
		t.Fatal(err)
	}

	// Change the merged view as a program in the sandbox does.
	writeTestFile(t, filepath.Join(merged, "change.txt"), "new\n", 0o644)
	writeTestFile(t, filepath.Join(merged, "new.txt"), "added\n", 0o600)
	for _, err := range []error{
		os.Remove(filepath.Join(merged, "gone.txt")),
		os.RemoveAll(filepath.Join(merged, "dir")),
		os.Mkdir(filepath.Join(merged, "dir"), 0o755),
		os.WriteFile(filepath.Join(merged, "dir/new.txt"), []byte("in dir\n"), 0o644),
		os.Symlink("change.txt", filepath.Join(merged, "newlink")),
		os.Chmod(filepath.Join(merged, "new.txt"), 0o600),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(view, "x"), nil, 0o644); !errors.Is(err, unix.EROFS) {
		t.Fatalf("the view of the upper layer is not read-only: %v", err)
	}

	got := reviewItems(t, reviewEntries(reviewBatches(t, g)))
	want := []reviewItem{
		{Path: "change.txt", Type: guestproto.ReviewFile, Mode: 0o644, Size: 4, SHA256: sha256Hex("new\n")},
		{Path: "dir", Type: guestproto.ReviewDirectory, Mode: 0o755, Opaque: true},
		{Path: "dir/new.txt", Type: guestproto.ReviewFile, Mode: 0o644, Size: 7, SHA256: sha256Hex("in dir\n")},
		{Path: "gone.txt", Type: guestproto.ReviewWhiteout},
		{Path: "new.txt", Type: guestproto.ReviewFile, Mode: 0o600, Size: 6, SHA256: sha256Hex("added\n")},
		{Path: "newlink", Type: guestproto.ReviewSymlink, Link: "change.txt"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("entries:\n%+v\nwant:\n%+v", got, want)
	}

	items := readTarItems(t, reviewGetData(t, g, "new.txt", "dir", "dir/new.txt", "newlink", "change.txt"))
	wantTar := []tarItem{
		{Name: "new.txt", Typeflag: tar.TypeReg, Mode: 0o600, Body: "added\n"},
		{Name: "dir/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "dir/new.txt", Typeflag: tar.TypeReg, Mode: 0o644, Body: "in dir\n"},
		{Name: "newlink", Typeflag: tar.TypeSymlink, Mode: 0o777, Link: "change.txt"},
		{Name: "change.txt", Typeflag: tar.TypeReg, Mode: 0o644, Body: "new\n"},
	}
	if !slices.Equal(items, wantTar) {
		t.Fatalf("tar entries:\n%+v\nwant:\n%+v", items, wantTar)
	}
	// A whiteout has no data: the stream ends with no tar entry.
	if data := reviewGetData(t, g, "gone.txt"); len(data) != 0 {
		t.Fatalf("the stream of a whiteout has %d bytes", len(data))
	}
	waitLog(t, g, "review.get: ")

	// The host versions of an apply, after changes on the host.
	st := syncStream(t, g)
	for _, c := range []struct {
		it   guestproto.ReviewSync
		body string
	}{
		{guestproto.ReviewSync{Path: "change.txt", Have: sha256Hex("new\n"), Mode: 0o644}, "host\n"},
		{guestproto.ReviewSync{Path: "gone.txt", Mode: 0o644}, "back\n"},
		{guestproto.ReviewSync{Path: "new.txt", Have: sha256Hex("added\n"), Remove: true}, ""},
	} {
		if got := syncOne(t, st, c.it, c.body); got != guestproto.SyncDone {
			t.Errorf("%s: %q", c.it.Path, got)
		}
	}
	for p, want := range map[string]string{"change.txt": "host\n", "gone.txt": "back\n"} {
		if got := readTestFile(t, filepath.Join(merged, p)); got != want {
			t.Errorf("%s has %q, want %q", p, got, want)
		}
	}
	got = reviewItems(t, reviewEntries(reviewBatches(t, g)))
	want = []reviewItem{
		{Path: "change.txt", Type: guestproto.ReviewFile, Mode: 0o644, Size: 5, SHA256: sha256Hex("host\n")},
		{Path: "dir", Type: guestproto.ReviewDirectory, Mode: 0o755, Opaque: true},
		{Path: "dir/new.txt", Type: guestproto.ReviewFile, Mode: 0o644, Size: 7, SHA256: sha256Hex("in dir\n")},
		{Path: "gone.txt", Type: guestproto.ReviewFile, Mode: 0o644, Size: 5, SHA256: sha256Hex("back\n")},
		{Path: "newlink", Type: guestproto.ReviewSymlink, Link: "change.txt"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("entries after the host versions:\n%+v\nwant:\n%+v", got, want)
	}
}
