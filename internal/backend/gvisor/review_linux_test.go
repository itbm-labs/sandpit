package gvisor

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/overlay"
	"github.com/itbm-labs/sandpit/internal/userns"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

// readReviewList reads guestproto.ReviewBatch frames until the last batch.
func readReviewList(r io.Reader) ([]guestproto.ReviewEntry, error) {
	var out []guestproto.ReviewEntry
	for {
		b, err := guestproto.ReadReviewBatch(r)
		if err != nil {
			return out, err
		}
		out = append(out, b.Entries...)
		if b.Done {
			return out, nil
		}
	}
}

// mustReviewList runs ReviewList of the stopped sandbox id.
func mustReviewList(t *testing.T, d *driver, id string) []guestproto.ReviewEntry {
	t.Helper()
	var buf bytes.Buffer
	if err := d.ReviewList(context.Background(), id, &buf); err != nil {
		t.Fatal(err)
	}
	list, err := readReviewList(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if buf.Len() != 0 {
		t.Errorf("%d bytes after the last batch", buf.Len())
	}
	return list
}

// tarEntry is one entry of a review tar stream.
type tarEntry struct {
	name string
	typ  byte
	mode int64
	link string
	data string
}

// readReviewTar reads a whole tar stream.
func readReviewTar(b []byte) ([]tarEntry, error) {
	var out []tarEntry
	tr := tar.NewReader(bytes.NewReader(b))
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return out, err
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			return out, err
		}
		out = append(out, tarEntry{name: hdr.Name, typ: hdr.Typeflag, mode: hdr.Mode, link: hdr.Linkname, data: string(data)})
	}
}

// mustReviewGet runs ReviewGet of the stopped sandbox id.
func mustReviewGet(t *testing.T, d *driver, id string, paths []string) []tarEntry {
	t.Helper()
	var buf bytes.Buffer
	if err := d.ReviewGet(context.Background(), id, paths, &buf); err != nil {
		t.Fatal(err)
	}
	entries, err := readReviewTar(buf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

func tarNames(entries []tarEntry) []string {
	var names []string
	for _, e := range entries {
		names = append(names, e.name)
	}
	return names
}

func sha(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// reviewSpec is a spec of a sandbox in review mode with the workspace ws.
func reviewSpec(d *driver, ws string) *backend.Spec {
	data, _, _ := d.dirs(testID)
	return &backend.Spec{
		ID:   testID,
		Name: "rev",
		Mounts: []backend.Mount{
			{Source: ws, Destination: "/work/app", ReadOnly: true, Review: true},
			{Source: ws, Destination: "/ref", ReadOnly: true},
		},
		Shadows: []backend.Shadow{{GuestPath: "/work/app/node_modules", HostDir: filepath.Join(data, vmmconf.ShadowDir, "0")}},
		Guest:   guestproto.Config{AgentUser: "agent", AgentUID: 1000, AgentGID: 1000},
	}
}

// TestReviewSpecChecks checks the rules of a review mount in a spec.
func TestReviewSpecChecks(t *testing.T) {
	d := testDriver(t)
	ws := t.TempDir()
	if _, _, err := d.checkSpec(reviewSpec(d, ws)); err != nil {
		t.Fatalf("a good spec: %v", err)
	}
	for name, change := range map[string]func(s *backend.Spec){
		"second mount": func(s *backend.Spec) { s.Mounts[0].Review, s.Mounts[1].Review = false, true },
		"read-write":   func(s *backend.Spec) { s.Mounts[0].ReadOnly = false },
		"prune only": func(s *backend.Spec) {
			s.Mounts[0].Review = false
			s.ReviewPrune = []guestproto.ReviewPrune{{Path: "a", Type: guestproto.ReviewWhiteout}}
		},
	} {
		s := reviewSpec(d, ws)
		change(s)
		if _, _, err := d.checkSpec(s); err == nil {
			t.Errorf("%s: checkSpec accepted the spec", name)
		}
	}

	// The review mount goes from the mounts to the review section.
	s := reviewSpec(d, ws+"/")
	mounts, review := splitReviewMount(s)
	if review == nil || review.Lower != ws || review.Target != "/work/app" {
		t.Errorf("review section %+v", review)
	}
	if len(mounts) != 1 || mounts[0].Destination != "/ref" || mounts[0].Review {
		t.Errorf("mounts %+v", mounts)
	}
	if len(s.Mounts) != 2 {
		t.Error("splitReviewMount changed the spec")
	}
	s.Mounts[0].Review = false
	if mounts, review := splitReviewMount(s); review != nil || len(mounts) != 2 {
		t.Errorf("a spec in direct mode: %+v, %+v", mounts, review)
	}

	// The review section is valid in vmm.json.
	data, run, _ := d.dirs(testID)
	cfg := &vmmconf.Config{
		Version: vmmconf.Version, SandboxID: testID, Hostname: "rev", RuntimeDir: run, DataDir: data,
		LowerDirs: []string{"/templates/rootfs"}, InitPath: "/usr/lib/sandpit/sandpit-init",
		Runsc: vmmconf.Runsc{Path: "/usr/bin/runsc", Platform: "systrap"},
	}
	cfg.Mounts, cfg.Review = splitReviewMount(reviewSpec(d, ws))
	if err := cfg.Validate(); err != nil {
		t.Errorf("vmm.json of a sandbox in review mode: %v", err)
	}
}

// TestReviewFiles checks the data folders, the guest config and the prune
// list of a sandbox in review mode, and that the driver makes no mount
// point in the host workspace.
func TestReviewFiles(t *testing.T) {
	d := testDriver(t)
	ws := t.TempDir()
	spec := reviewSpec(d, ws)
	spec.ReviewPrune = []guestproto.ReviewPrune{
		{Path: "a.txt", Type: guestproto.ReviewFile, SHA256: sha("a")},
		{Path: "gone", Type: guestproto.ReviewWhiteout},
	}
	if err := d.Prepare(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	data, _, _ := d.dirs(testID)
	for _, dir := range []string{"review", "review/upper", "review/work"} {
		if fi, err := os.Lstat(filepath.Join(data, dir)); err != nil || !fi.IsDir() {
			t.Errorf("%s: %v", dir, err)
		}
	}
	files := filepath.Join(data, vmmconf.GuestFilesDir)
	if err := writeGuestFiles(files, spec); err != nil {
		t.Fatal(err)
	}
	var g guestproto.Config
	b, err := os.ReadFile(filepath.Join(files, vmmconf.GuestConfigFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	want := &guestproto.ReviewConfig{Path: "/work/app", Upper: guestproto.ReviewUpperDir, UserXattr: true}
	if !reflect.DeepEqual(g.Review, want) {
		t.Errorf("Config.Review = %+v, want %+v", g.Review, want)
	}
	list, err := guestproto.ReadReviewPrune(filepath.Join(files, guestproto.ReviewPruneName))
	if err != nil || !reflect.DeepEqual(list, spec.ReviewPrune) {
		t.Errorf("the prune list: %+v, %v", list, err)
	}
	// No items: an empty JSON array.
	spec.ReviewPrune = nil
	if err := writeGuestFiles(files, spec); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(files, guestproto.ReviewPruneName)); err != nil || string(b) != "[]" {
		t.Errorf("an empty prune list: %q, %v", b, err)
	}
	// A bad item stops the start.
	spec.ReviewPrune = []guestproto.ReviewPrune{{Path: "../x", Type: guestproto.ReviewFile}}
	if err := writeGuestFiles(files, spec); err == nil {
		t.Error("writeGuestFiles accepted a bad prune item")
	}
	// The spec of the manager can have Config.Review with other values;
	// the driver sets them for gVisor. Direct mode has no review config
	// and no prune list.
	spec.ReviewPrune = nil
	spec.Mounts[0].Review = false
	spec.Guest.Review = &guestproto.ReviewConfig{Path: "/x", Upper: "/y"}
	if err := writeGuestFiles(files, spec); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(filepath.Join(files, vmmconf.GuestConfigFile))
	g = guestproto.Config{}
	if err := json.Unmarshal(b, &g); err != nil || g.Review != nil {
		t.Errorf("Config.Review in direct mode: %+v, %v", g.Review, err)
	}
	if _, err := os.Lstat(filepath.Join(files, guestproto.ReviewPruneName)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the prune list in direct mode: %v", err)
	}

	// The shadow folder of the review workspace has no mount point in
	// the host workspace; the shadow folder of a direct workspace has.
	spec.Mounts[0].Review = true
	if err := makeShadowMountPoints(spec); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(ws, "node_modules")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the driver made a mount point in the review workspace: %v", err)
	}
	spec.Mounts[0].Review = false
	if err := makeShadowMountPoints(spec); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(filepath.Join(ws, "node_modules")); err != nil || !fi.IsDir() {
		t.Errorf("the mount point in a direct workspace: %v", err)
	}
}

// reviewUpper makes the data folder of the sandbox testID and returns the
// upper layer folder of its review overlay.
func reviewUpper(t *testing.T, d *driver) string {
	t.Helper()
	data, _, err := d.dirs(testID)
	if err != nil {
		t.Fatal(err)
	}
	upper := filepath.Join(data, vmmconf.ReviewDir, vmmconf.UpperDir)
	if err := os.MkdirAll(upper, 0o755); err != nil {
		t.Fatal(err)
	}
	return upper
}

// fillReviewUpper makes a test upper layer: files, folders, a whiteout,
// an opaque folder and symbolic links to a folder outside it. It returns
// the outside folder, which has a file "secret". It skips the test when
// the file system cannot hold user attributes or whiteouts.
func fillReviewUpper(t *testing.T, upper string) string {
	t.Helper()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret"), []byte("secret data"), 0o600); err != nil {
		t.Fatal(err)
	}
	put(t, upper, "a.txt", "file", "a", 0o644, -1, -1)
	put(t, upper, "bin", "dir", "", 0o755, -1, -1)
	put(t, upper, "bin/run", "file", "#!/bin/sh\n", 0o755, -1, -1)
	put(t, upper, "out", "link", outside, 0, -1, -1)
	put(t, upper, "pass", "link", "/etc/passwd", 0, -1, -1)
	put(t, upper, "src", "dir", "", 0o755, -1, -1)
	put(t, upper, "src/new.go", "file", "package x\n", 0o600, -1, -1)
	if err := unix.Setxattr(filepath.Join(upper, "src"), "user.overlay.opaque", []byte("y"), 0); err != nil {
		t.Skipf("set a user attribute: %v", err)
	}
	if err := unix.Mknod(filepath.Join(upper, "gone"), unix.S_IFCHR, 0); err != nil {
		t.Skipf("make a whiteout: %v", err)
	}
	// A trusted attribute is not the attribute of a gVisor overlay.
	if os.Geteuid() == 0 {
		if err := unix.Setxattr(filepath.Join(upper, "bin"), "trusted.overlay.opaque", []byte("y"), 0); err != nil {
			t.Fatal(err)
		}
	}
	return outside
}

// checkReviewReads runs the reads of a stopped sandbox with the plan and
// checks their results. The upper layer has the entries of
// fillReviewUpper.
func checkReviewReads(t *testing.T, d *driver, plan userns.Plan, outside string) {
	t.Helper()
	ctx := context.Background()
	var buf bytes.Buffer
	if err := d.reviewList(ctx, testID, &buf, true, plan); err != nil {
		t.Fatal(err)
	}
	list, err := readReviewList(&buf)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	byPath := map[string]guestproto.ReviewEntry{}
	for _, e := range list {
		paths = append(paths, e.Path)
		byPath[e.Path] = e
	}
	if want := []string{"a.txt", "bin", "bin/run", "gone", "out", "pass", "src", "src/new.go"}; !reflect.DeepEqual(paths, want) {
		t.Fatalf("the list %q, want %q", paths, want)
	}
	for path, want := range map[string]guestproto.ReviewEntry{
		"a.txt":      {Path: "a.txt", Type: guestproto.ReviewFile, Mode: 0o644, Size: 1, SHA256: sha("a")},
		"bin":        {Path: "bin", Type: guestproto.ReviewDirectory, Mode: 0o755},
		"bin/run":    {Path: "bin/run", Type: guestproto.ReviewFile, Mode: 0o755, Size: 10, SHA256: sha("#!/bin/sh\n")},
		"gone":       {Path: "gone", Type: guestproto.ReviewWhiteout},
		"out":        {Path: "out", Type: guestproto.ReviewSymlink, Mode: 0o777, Link: outside},
		"pass":       {Path: "pass", Type: guestproto.ReviewSymlink, Mode: 0o777, Link: "/etc/passwd"},
		"src":        {Path: "src", Type: guestproto.ReviewDirectory, Mode: 0o755, Opaque: true},
		"src/new.go": {Path: "src/new.go", Type: guestproto.ReviewFile, Mode: 0o600, Size: 10, SHA256: sha("package x\n")},
	} {
		got := byPath[path]
		got.Since = 0
		if path == "gone" {
			got.Mode = 0
		}
		if got != want {
			t.Errorf("%s = %+v, want %+v", path, got, want)
		}
	}

	// The tar stream, in the sequence of the request.
	buf.Reset()
	if err := d.reviewGet(ctx, testID, []string{"src/new.go", "out", "bin", "a.txt"}, &buf, plan); err != nil {
		t.Fatal(err)
	}
	entries, err := readReviewTar(buf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if got := tarNames(entries); !reflect.DeepEqual(got, []string{"src/new.go", "out", "bin/", "a.txt"}) {
		t.Fatalf("the tar entries %q", got)
	}
	if e := entries[0]; e.typ != tar.TypeReg || e.data != "package x\n" || e.mode != 0o600 {
		t.Errorf("src/new.go: %+v", e)
	}
	if e := entries[1]; e.typ != tar.TypeSymlink || e.link != outside || e.data != "" {
		t.Errorf("the link: %+v", e)
	}
	if strings.Contains(buf.String(), "secret data") {
		t.Error("the tar stream has data from outside the upper layer")
	}

	// A link in the upper layer is never followed.
	for _, p := range []string{"out/secret", "pass/x"} {
		buf.Reset()
		err := d.reviewGet(ctx, testID, []string{"a.txt", p}, &buf, plan)
		if err == nil {
			t.Errorf("ReviewGet of %s worked", p)
		}
		if strings.Contains(buf.String(), "secret data") {
			t.Errorf("ReviewGet of %s gave data from outside the upper layer", p)
		}
	}
	// A whiteout and a missing entry are not in a tar stream.
	for _, p := range []string{"gone", "missing"} {
		if err := d.reviewGet(ctx, testID, []string{p}, io.Discard, plan); err == nil {
			t.Errorf("ReviewGet of %s worked", p)
		}
	}
	// The limits of the request apply before the read.
	tooMany := make([]string, guestproto.MaxReviewGetPaths+1)
	for i := range tooMany {
		tooMany[i] = "a.txt"
	}
	buf.Reset()
	if err := d.reviewGet(ctx, testID, tooMany, &buf, plan); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Errorf("ReviewGet of %d paths: %v", len(tooMany), err)
	}
	if buf.Len() != 0 {
		t.Error("a refused request wrote data")
	}
	// The largest request works.
	buf.Reset()
	if err := d.reviewGet(ctx, testID, tooMany[1:], &buf, plan); err != nil {
		t.Errorf("ReviewGet of %d paths: %v", len(tooMany)-1, err)
	} else if entries, err := readReviewTar(buf.Bytes()); err != nil || len(entries) != guestproto.MaxReviewGetPaths {
		t.Errorf("ReviewGet of %d paths gave %d entries: %v", len(tooMany)-1, len(entries), err)
	}
	for _, bad := range []string{"", "/a.txt", "../a.txt", "a/./b", "a\x00b", "a\\b", string([]byte{0xff})} {
		if err := d.reviewGet(ctx, testID, []string{bad}, io.Discard, plan); err == nil {
			t.Errorf("ReviewGet of %q worked", bad)
		}
	}
	// An error of the writer is the error of the read.
	stop := errors.New("the reader stopped")
	if err := d.reviewGet(ctx, testID, tooMany[1:], failWriter{stop}, plan); !errors.Is(err, stop) {
		t.Errorf("ReviewGet to a writer that fails: %v", err)
	}
	if err := d.reviewList(ctx, testID, failWriter{stop}, true, plan); err == nil {
		t.Error("ReviewList to a writer that fails worked")
	}
	// A cancelled context stops the read.
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if err := d.reviewList(cctx, testID, io.Discard, true, plan); err == nil {
		t.Error("ReviewList with a cancelled context worked")
	}
}

// TestReviewReadsRoot reads the upper layer of a stopped sandbox in this
// process, as a daemon with root does.
func TestReviewReadsRoot(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("this test needs root")
	}
	d := testDriver(t)
	upper := reviewUpper(t, d)
	outside := fillReviewUpper(t, upper)
	checkReviewReads(t, d, userns.Plan{}, outside)
}

// TestReviewReadsRootlessPlan reads the upper layer of a stopped sandbox
// with a rootless plan, through "sandpit-vmm review-list" and "sandpit-vmm
// review-get" in a new user namespace. As root, it uses its own
// subordinate ranges and writes the maps itself. As a user with
// subordinate IDs (sandtest), it uses the real plan of the user.
func TestReviewReadsRootlessPlan(t *testing.T) {
	if testing.Short() {
		t.Skip("this test builds sandpit-vmm")
	}
	var plan userns.Plan
	if os.Geteuid() == 0 {
		plan = userns.Plan{Rootless: true, HostUID: 0, HostGID: 0,
			SubUID: userns.Range{Start: 200000, Count: 65536}, SubGID: userns.Range{Start: 300000, Count: 65536}}
		old := writeMappings
		writeMappings = directMappings
		t.Cleanup(func() { writeMappings = old })
	} else {
		var err error
		if plan, err = userns.NewPlan(); err != nil {
			t.Skipf("no rootless plan for this user: %v", err)
		}
	}
	vmm, _ := testBinaries(t)
	d := testDriver(t)
	d.opts.VMMPath = vmm
	upper := reviewUpper(t, d)
	outside := fillReviewUpper(t, upper)
	if os.Geteuid() == 0 {
		// A file of a subordinate ID with mode 0600: the namespace reads
		// it as root of the namespace.
		if err := os.Lchown(filepath.Join(upper, "src", "new.go"), plan.SubUID.Start+999, plan.SubGID.Start+999); err != nil {
			t.Fatal(err)
		}
	}
	checkReviewReads(t, d, plan, outside)

	// A failure of the command keeps its text, cleaned.
	if err := os.Rename(upper, upper+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(upper+".old", upper); err != nil {
		t.Fatal(err)
	}
	err := d.reviewList(context.Background(), testID, io.Discard, true, plan)
	if err == nil || !strings.Contains(err.Error(), "not a folder") {
		t.Errorf("ReviewList of a link: %v", err)
	}
	var ve *vmmError
	if err := d.reviewWithVMM(context.Background(), plan, strings.NewReader("[]"), io.Discard,
		"review-get", "--src=relative", "--plan={}"); !errors.As(err, &ve) || ve.code != 1 || !strings.Contains(err.Error(), "absolute") {
		t.Errorf("review-get of a relative path: %v", err)
	}
	if err := d.reviewWithVMM(context.Background(), plan, strings.NewReader(`["a.txt"`), io.Discard,
		"review-get", "--src="+upper+".old", "--plan={}"); !errors.As(err, &ve) || !strings.Contains(err.Error(), "JSON array") {
		t.Errorf("review-get with a bad path list: %v", err)
	}
}

// TestReviewReadsNoUpper reads a sandbox that has no upper layer yet, and
// a sandbox with no disk.
func TestReviewReadsNoUpper(t *testing.T) {
	d := testDriver(t)
	ctx := context.Background()
	if err := d.ReviewList(ctx, "../bad", io.Discard); err == nil {
		t.Error("ReviewList of a bad ID worked")
	}
	if err := d.ReviewGet(ctx, "../bad", nil, io.Discard); err == nil {
		t.Error("ReviewGet of a bad ID worked")
	}
	for _, plan := range []userns.Plan{{}, {Rootless: true}} {
		if err := d.reviewList(ctx, testID, io.Discard, true, plan); err == nil || !strings.Contains(err.Error(), "no disk") {
			t.Errorf("ReviewList with no disk: %v", err)
		}
	}
	data, _, _ := d.dirs(testID)
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	// The plan does not matter: the driver does not start sandpit-vmm.
	for _, plan := range []userns.Plan{{}, {Rootless: true}} {
		var buf bytes.Buffer
		if err := d.reviewList(ctx, testID, &buf, true, plan); err != nil {
			t.Fatal(err)
		}
		if list, err := readReviewList(&buf); err != nil || len(list) != 0 {
			t.Errorf("the list of a sandbox with no upper layer: %+v, %v", list, err)
		}
		buf.Reset()
		if err := d.reviewGet(ctx, testID, nil, &buf, plan); err != nil {
			t.Fatal(err)
		}
		if entries, err := readReviewTar(buf.Bytes()); err != nil || len(entries) != 0 || buf.Len() == 0 {
			t.Errorf("the tar stream of no paths: %+v, %v", entries, err)
		}
		if err := d.reviewGet(ctx, testID, []string{"a"}, io.Discard, plan); err == nil {
			t.Error("ReviewGet of a path with no upper layer worked")
		}
	}
	// An upper layer that is not a folder.
	if err := os.MkdirAll(filepath.Join(data, vmmconf.ReviewDir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/", filepath.Join(data, vmmconf.ReviewDir, vmmconf.UpperDir)); err != nil {
		t.Fatal(err)
	}
	if err := d.reviewList(ctx, testID, io.Discard, true, userns.Plan{}); err == nil || !strings.Contains(err.Error(), "not a folder") {
		t.Errorf("ReviewList of a link: %v", err)
	}
}

// TestReviewReadsRunning checks that the driver reads the review overlay of
// a running sandbox, with no lock of the sandbox: a long read must not hold
// a stop. A read that starts while the sandbox starts or stops waits.
func TestReviewReadsRunning(t *testing.T) {
	d := testDriver(t)
	upper := reviewUpper(t, d)
	if err := os.WriteFile(filepath.Join(upper, "a.txt"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	fakeHelper(t, d)
	ctx := context.Background()
	for _, hash := range []bool{true, false} {
		var buf bytes.Buffer
		if err := d.reviewList(ctx, testID, &buf, hash, userns.Plan{}); err != nil {
			t.Fatalf("the list of a running sandbox: %v", err)
		}
		list, err := readReviewList(&buf)
		if err != nil {
			t.Fatal(err)
		}
		want := ""
		if hash {
			want = sha("a")
		}
		if len(list) != 1 || list[0].Path != "a.txt" || list[0].SHA256 != want || list[0].Size != 1 {
			t.Errorf("the list with hash %v: %+v", hash, list)
		}
	}
	var buf bytes.Buffer
	if err := d.reviewGet(ctx, testID, []string{"a.txt"}, &buf, userns.Plan{}); err != nil {
		t.Fatalf("ReviewGet of a running sandbox: %v", err)
	}
	if entries, err := readReviewTar(buf.Bytes()); err != nil || len(entries) != 1 || entries[0].data != "a" {
		t.Errorf("the tar stream of a running sandbox: %+v, %v", entries, err)
	}
	// While the list waits for its reader, the lock is free.
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- d.reviewList(ctx, testID, pw, true, userns.Plan{}); pw.Close() }()
	if _, err := io.ReadFull(pr, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	locked := make(chan func(), 1)
	go func() { locked <- d.lock(testID) }()
	select {
	case unlock := <-locked:
		unlock()
	case <-time.After(10 * time.Second):
		t.Error("a list of a running sandbox holds the lock of the sandbox")
	}
	if _, err := io.Copy(io.Discard, pr); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	// The read takes the lock for a moment to see the state, so it waits
	// for a start or a stop.
	unlock := d.lock(testID)
	go func() { done <- d.reviewList(ctx, testID, io.Discard, true, userns.Plan{}) }()
	select {
	case err := <-done:
		t.Errorf("the list did not wait for the lock: %v", err)
		unlock()
	case <-time.After(100 * time.Millisecond):
		unlock()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
}

// fakeHelper starts a process that the driver takes for the helper of the
// sandbox testID, so the sandbox is running.
func fakeHelper(t *testing.T, d *driver) {
	t.Helper()
	_, run, _ := d.dirs(testID)
	if err := os.MkdirAll(run, 0o700); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe)
	cmd.Args = []string{"sandpit-vmm", "gvisor", "--config", filepath.Join(run, vmmconf.ConfigFile)}
	cmd.Env = append(os.Environ(), "GVISOR_TEST_SLEEP=1")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(waited) }()
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-waited })
	if err := os.WriteFile(filepath.Join(run, vmmconf.PIDFile), []byte(strconv.Itoa(cmd.Process.Pid)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if st, _ := d.Status(context.Background(), testID); st.State == backend.StateRunning {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("Status does not find the fake helper")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestReviewBoot reads the list that the helper made at the start.
func TestReviewBoot(t *testing.T) {
	d := testDriver(t)
	ctx := context.Background()
	if err := d.ReviewBoot(ctx, "../bad", io.Discard); err == nil {
		t.Error("ReviewBoot of a bad ID worked")
	}
	upper := reviewUpper(t, d)
	if err := d.ReviewBoot(ctx, testID, io.Discard); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("ReviewBoot with no list: %v", err)
	}
	if err := os.WriteFile(filepath.Join(upper, "a.txt"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := overlay.WriteBootList(ctx, upper, filepath.Dir(upper), guestproto.ReviewBootName, true); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := d.ReviewBoot(ctx, testID, &buf); err != nil {
		t.Fatal(err)
	}
	if list, err := readReviewList(&buf); err != nil || len(list) != 1 || list[0].Path != "a.txt" || list[0].SHA256 != "" {
		t.Errorf("the boot list: %+v, %v", list, err)
	}
	// Never through a link.
	list := filepath.Join(filepath.Dir(upper), guestproto.ReviewBootName)
	if err := os.Remove(list); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/passwd", list); err != nil {
		t.Fatal(err)
	}
	if err := d.ReviewBoot(ctx, testID, io.Discard); err == nil {
		t.Error("ReviewBoot follows a link")
	}
}

func TestPathListReader(t *testing.T) {
	read := func(paths []string) string {
		t.Helper()
		// A small buffer reads each part in more than one call.
		var b strings.Builder
		r := newPathListReader(paths)
		buf := make([]byte, 3)
		for {
			n, err := r.Read(buf)
			b.Write(buf[:n])
			if errors.Is(err, io.EOF) {
				return b.String()
			}
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	if got := read([]string{"a<b>&c", "d\"e", "\x01", "ü"}); got != "[\"a<b>&c\",\"d\\\"e\",\"\\u0001\",\"ü\"]\n" {
		t.Errorf("the path list %q", got)
	}
	for _, paths := range [][]string{nil, {}} {
		if got := read(paths); got != "[]\n" {
			t.Errorf("no paths: %q", got)
		}
	}
	// The largest list that ReviewGet accepts, with control characters
	// that need 6 bytes each in JSON, stays under the limit of
	// "sandpit-vmm review-get" (maxReviewGetInput in package vmm).
	const vmmLimit = guestproto.MaxReviewGetPaths*(6*guestproto.MaxReviewPath+3) + 3
	name := strings.Repeat("\x01", 240)
	long := strings.Repeat(name+"/", 16) + name
	if _, err := guestproto.CleanReviewPath(long); err != nil || len(long) != guestproto.MaxReviewPath {
		t.Fatalf("the long path (%d bytes): %v", len(long), err)
	}
	paths := slices.Repeat([]string{long}, guestproto.MaxReviewGetPaths)
	n, err := io.Copy(io.Discard, newPathListReader(paths))
	if err != nil || n > vmmLimit {
		t.Errorf("the largest path list has %d bytes (limit %d): %v", n, vmmLimit, err)
	}
	dec := json.NewDecoder(newPathListReader(paths[:3]))
	var got []string
	if err := dec.Decode(&got); err != nil || !reflect.DeepEqual(got, paths[:3]) {
		t.Errorf("round trip: %d paths, %v", len(got), err)
	}
}
