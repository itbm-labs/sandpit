package sandbox

import (
	"archive/tar"
	"bytes"
	"compress/zlib"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/review"
	"github.com/itbm-labs/sandpit/internal/waittest"
)

// fakeUpper is the upper layer of a fake review overlay. Its entries are
// as the guest agent lists them, and data holds the content of the files.
type fakeUpper struct {
	mu      sync.Mutex
	entries map[string]guestproto.ReviewEntry
	data    map[string][]byte
	// listFail, when it is not empty, is the error answer of each list of
	// the guest. cut ends each list before its last batch. truncated sets
	// ReviewBatch.Truncated in the last batch.
	listFail  string
	cut       bool
	truncated bool
	// scanTime is the duration of each scan.
	scanTime time.Duration
	// boot are the entries of the last start, after the prune.
	boot []guestproto.ReviewEntry
	// lists counts the lists with the SHA-256, and scans the other lists.
	// gets holds the paths of each get. prunes holds the prune list of each
	// start.
	lists  int
	scans  int
	gets   [][]string
	prunes [][]guestproto.ReviewPrune
	// synced are the items of OpReviewSync, and batches the sizes of their
	// batches. syncResult is the answer to each one, or empty.
	synced     []guestproto.ReviewSync
	batches    []int
	syncResult string
	// onGet, when it is not nil, runs before each get. It has the lock.
	onGet func(u *fakeUpper)
}

func newFakeUpper() *fakeUpper {
	return &fakeUpper{entries: map[string]guestproto.ReviewEntry{}, data: map[string][]byte{}}
}

// put adds the entry e with its content. As the overlay does, it also adds
// a folder entry for each parent folder that the upper layer does not
// have. An entry with no Since came into the upper layer now.
func (u *fakeUpper) put(e guestproto.ReviewEntry, data []byte) {
	u.mu.Lock()
	defer u.mu.Unlock()
	now := time.Now().UnixNano()
	if e.Since == 0 {
		e.Since = now
	}
	for dir := path.Dir(e.Path); dir != "."; dir = path.Dir(dir) {
		if _, ok := u.entries[dir]; !ok {
			u.entries[dir] = guestproto.ReviewEntry{Path: dir, Type: guestproto.ReviewDirectory, Mode: 0o755, Since: now}
		}
	}
	u.entries[e.Path] = e
	u.data[e.Path] = data
}

// file adds a file that came into the upper layer now.
func (u *fakeUpper) file(p, body string) { u.fileAt(p, body, 0) }

// fileAt adds a file that came into the upper layer at since, in Unix
// nanoseconds.
func (u *fakeUpper) fileAt(p, body string, since int64) {
	sum := sha256.Sum256([]byte(body))
	u.put(guestproto.ReviewEntry{
		Path: p, Type: guestproto.ReviewFile, Mode: 0o644, Size: int64(len(body)),
		SHA256: hex.EncodeToString(sum[:]), Since: since,
	}, []byte(body))
}

// whiteout adds a whiteout: the sandbox removed the host entry.
func (u *fakeUpper) whiteout(p string) {
	u.put(guestproto.ReviewEntry{Path: p, Type: guestproto.ReviewWhiteout}, nil)
}

func (u *fakeUpper) has(p string) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	_, ok := u.entries[p]
	return ok
}

func (u *fakeUpper) set(f func(u *fakeUpper)) {
	u.mu.Lock()
	defer u.mu.Unlock()
	f(u)
}

func (u *fakeUpper) counts() (lists, gets int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.lists, len(u.gets)
}

// list returns the entries, sorted by path.
func (u *fakeUpper) list() []guestproto.ReviewEntry {
	u.mu.Lock()
	defer u.mu.Unlock()
	out := make([]guestproto.ReviewEntry, 0, len(u.entries))
	for _, e := range u.entries {
		out = append(out, e)
	}
	slices.SortFunc(out, func(a, b guestproto.ReviewEntry) int { return strings.Compare(a.Path, b.Path) })
	return out
}

// writeList writes the list as the guest agent does: ReviewBatch frames
// until the last batch.
func (u *fakeUpper) writeList(w io.Writer) error {
	u.mu.Lock()
	u.lists++
	u.mu.Unlock()
	return u.write(w, u.list())
}

// writeScan is writeList with no SHA-256.
func (u *fakeUpper) writeScan(w io.Writer) error {
	u.mu.Lock()
	u.scans++
	scanTime := u.scanTime
	u.mu.Unlock()
	time.Sleep(scanTime)
	list := u.list()
	for i := range list {
		list[i].SHA256 = ""
	}
	return u.write(w, list)
}

// writeBoot writes the list of the last start.
func (u *fakeUpper) writeBoot(w io.Writer) error {
	u.mu.Lock()
	boot := slices.Clone(u.boot)
	u.mu.Unlock()
	return u.write(w, boot)
}

func (u *fakeUpper) write(w io.Writer, rest []guestproto.ReviewEntry) error {
	u.mu.Lock()
	cut, truncated := u.cut, u.truncated
	u.mu.Unlock()
	if cut {
		// One batch that is not the last one, then the end of the stream.
		_, err := guestproto.WriteReviewBatch(w, rest[:min(1, len(rest))], false, false)
		return err
	}
	for {
		n, err := guestproto.WriteReviewBatch(w, rest, true, truncated)
		if err != nil {
			return err
		}
		rest = rest[n:]
		if len(rest) == 0 {
			return nil
		}
		if n == 0 {
			return errors.New("an entry does not fit in a batch")
		}
	}
}

// writeTar writes the tar stream of the entries at paths as the guest
// agent does.
func (u *fakeUpper) writeTar(w io.Writer, paths []string) error {
	u.mu.Lock()
	u.gets = append(u.gets, slices.Clone(paths))
	if u.onGet != nil {
		u.onGet(u)
	}
	u.mu.Unlock()
	tw := tar.NewWriter(w)
	for _, p := range paths {
		u.mu.Lock()
		e, ok := u.entries[p]
		data := u.data[p]
		u.mu.Unlock()
		if !ok {
			return fmt.Errorf("no upper entry %s", p)
		}
		h := &tar.Header{Name: p, Mode: int64(e.Mode)}
		switch e.Type {
		case guestproto.ReviewFile:
			h.Typeflag, h.Size = tar.TypeReg, int64(len(data))
		case guestproto.ReviewDirectory:
			h.Typeflag, h.Name = tar.TypeDir, p+"/"
		case guestproto.ReviewSymlink:
			h.Typeflag, h.Linkname = tar.TypeSymlink, e.Link
		default:
			return fmt.Errorf("the upper entry %s has no content", p)
		}
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if _, err := tw.Write(data); err != nil {
			return err
		}
	}
	return tw.Close()
}

// serve handles an OpReviewList or OpReviewGet call of the fake guest.
func (u *fakeUpper) serve(req guestproto.Request, st net.Conn) {
	u.mu.Lock()
	failText := u.listFail
	u.mu.Unlock()
	if req.Op == guestproto.OpReviewList && failText != "" {
		_ = guestproto.WriteJSON(st, guestproto.Response{Error: failText})
		return
	}
	if err := guestproto.WriteJSON(st, guestproto.Response{OK: true}); err != nil {
		return
	}
	switch {
	case req.Op == guestproto.OpReviewBoot:
		_ = u.writeBoot(st)
	case req.Op == guestproto.OpReviewSync:
		u.sync(st)
	case req.Op == guestproto.OpReviewList && req.NoHash:
		_ = u.writeScan(st)
	case req.Op == guestproto.OpReviewList:
		_ = u.writeList(st)
	default:
		_ = u.writeTar(st, req.Paths)
	}
}

// sync takes host versions as the guest agent does.
func (u *fakeUpper) sync(st net.Conn) {
	for {
		files, err := guestproto.ReadReviewSyncBatch(st)
		if err != nil {
			return
		}
		u.set(func(u *fakeUpper) { u.batches = append(u.batches, len(files)) })
		for _, f := range files {
			if guestproto.WriteJSON(st, guestproto.ReviewSynced{Result: u.syncFile(f.Item, f.Data)}) != nil {
				return
			}
		}
	}
}

// syncFile takes one host version, and gives the result.
func (u *fakeUpper) syncFile(it guestproto.ReviewSync, data []byte) string {
	res := guestproto.SyncDone
	u.mu.Lock()
	u.synced = append(u.synced, it)
	e, ok := u.entries[it.Path]
	have := ""
	if ok && e.Type == guestproto.ReviewFile {
		have = e.SHA256
	}
	mode := e.Mode
	switch {
	case u.syncResult != "":
		res = u.syncResult
	case have != it.Have:
		res = guestproto.SyncChanged
	case it.Remove:
		delete(u.entries, it.Path)
	}
	u.mu.Unlock()
	if res == guestproto.SyncDone && !it.Remove {
		if it.Mode != 0 {
			mode = it.Mode
		}
		u.put(guestproto.ReviewEntry{Path: it.Path, Type: guestproto.ReviewFile, Mode: mode, Size: it.Size, SHA256: it.SHA256}, data)
	}
	return res
}

// text gives the content of the file p in the upper layer.
func (u *fakeUpper) text(p string) string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return string(u.data[p])
}

// prune applies a prune list as a backend does before it mounts the
// overlay: it removes each upper entry that is still the same. It removes
// a folder only when the folder has no entries.
func (u *fakeUpper) prune(list []guestproto.ReviewPrune) {
	defer func() {
		boot := u.list()
		u.set(func(u *fakeUpper) { u.boot = boot })
	}()
	u.mu.Lock()
	defer u.mu.Unlock()
	u.prunes = append(u.prunes, slices.Clone(list))
	items := slices.Clone(list)
	// The entries under a folder come before the folder.
	slices.SortFunc(items, func(a, b guestproto.ReviewPrune) int { return strings.Compare(b.Path, a.Path) })
	for _, it := range items {
		e, ok := u.entries[it.Path]
		if !ok || e.Type != it.Type || e.SHA256 != it.SHA256 || e.Link != it.Link {
			continue
		}
		if e.Type == guestproto.ReviewDirectory && u.hasChildLocked(it.Path) {
			continue
		}
		delete(u.entries, it.Path)
		delete(u.data, it.Path)
	}
}

func (u *fakeUpper) hasChildLocked(dir string) bool {
	for p := range u.entries {
		if strings.HasPrefix(p, dir+"/") {
			return true
		}
	}
	return false
}

// reviewDriver is the fake driver with backend.ReviewReader. It reads the
// upper layer of the fake guest of a stopped sandbox.
type reviewDriver struct {
	*fakeDriver
	lists, gets atomic.Int32
}

var _ backend.ReviewReader = (*reviewDriver)(nil)

func (d *reviewDriver) stoppedUpper(id string) (*fakeUpper, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	b := d.boxes[id]
	switch {
	case b == nil:
		return nil, fmt.Errorf("no sandbox %s", id)
	case b.running:
		return nil, errors.New("the sandbox runs")
	}
	return b.guest.upper, nil
}

func (d *reviewDriver) ReviewList(_ context.Context, id string, w io.Writer) error {
	u, err := d.stoppedUpper(id)
	if err != nil {
		return err
	}
	d.lists.Add(1)
	return u.writeList(w)
}

func (d *reviewDriver) ReviewGet(_ context.Context, id string, paths []string, w io.Writer) error {
	u, err := d.stoppedUpper(id)
	if err != nil {
		return err
	}
	d.gets.Add(1)
	return u.writeTar(w, paths)
}

// withReviewReader gives the manager the fake driver with
// backend.ReviewReader.
func withReviewReader(te *testEnv, o *Options) {
	te.rr = &reviewDriver{fakeDriver: te.drv}
	o.Drivers = map[string]backend.Driver{"gvisor": te.rr}
}

var reviewFeatures = []string{guestproto.FeaturePortForward, guestproto.FeatureReview, guestproto.FeatureReviewScan, guestproto.FeatureReviewSync, guestproto.FeatureQuiesce}

// oldReviewFeatures are the features of a guest agent that cannot scan with
// no SHA-256, and has no list of its start.
var oldReviewFeatures = []string{guestproto.FeaturePortForward, guestproto.FeatureReview}

func writeText(t *testing.T, p, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readText(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// reviewBox makes a sandbox in review mode on a new workspace with the
// files a.txt and b.txt, and starts it with a guest that lists the
// features. It returns the sandbox, the workspace and the upper layer of
// the guest.
func reviewBox(te *testEnv, name string, features ...string) (*Sandbox, string, *fakeUpper) {
	te.t.Helper()
	ws := workspaceDir(te.t, name)
	writeText(te.t, filepath.Join(ws, "a.txt"), "hello\n")
	writeText(te.t, filepath.Join(ws, "b.txt"), "old\n")
	// The host files are older than the sandbox, also with the slack of the
	// base records.
	time.Sleep(60 * time.Millisecond)
	sb := te.create(CreateRequest{Agent: "claude", Workspace: ws, Mode: ModeReview})
	g := te.drv.guest(sb.ID)
	if features == nil {
		features = reviewFeatures
	}
	g.setForward(features, nil)
	te.mustOp(te.m.Start(bg, sb.Name))
	return te.get(sb.Name), ws, g.upper
}

func changePaths(d *review.Diff) []string {
	var out []string
	for _, c := range d.Changes {
		out = append(out, c.Path)
	}
	return out
}

func findChange(d *review.Diff, p string) *review.Change {
	for i := range d.Changes {
		if d.Changes[i].Path == p {
			return &d.Changes[i]
		}
	}
	return nil
}

// reviewEvents returns the data of the review events that ch has now, or
// gets until it is quiet for a short time.
func reviewEvents(ch <-chan events.Event, quiet time.Duration) []events.Review {
	var out []events.Review
	for _, ev := range waittest.Drain(ch, quiet) {
		if r, ok := ev.Data.(events.Review); ok {
			out = append(out, r)
		}
	}
	return out
}

func (te *testEnv) reviewRecords(id string) *review.State {
	te.t.Helper()
	te.mi.mu.Lock()
	e := te.mi.byID[id]
	te.mi.mu.Unlock()
	if e == nil {
		te.t.Fatalf("no sandbox %s", id)
	}
	return te.mi.reviewState(e)
}

func readPatch(t *testing.T, te *testEnv, key string, o PatchOptions) string {
	t.Helper()
	rc, err := te.m.Patch(bg, key, o)
	if err != nil {
		t.Fatalf("patch: %v", err)
	}
	defer rc.Close()
	b, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("read the patch: %v", err)
	}
	return string(b)
}

func TestReviewCreateRules(t *testing.T) {
	te := newTestEnv(t)
	_, err := te.m.Create(bg, CreateRequest{Agent: "claude", Mode: ModeReview})
	if e := wantCode(t, err, CodeInvalid); !strings.Contains(e.Message, "needs a workspace") {
		t.Errorf("message %q", e.Message)
	}
	ws := workspaceDir(t, "proj")
	other := workspaceDir(t, "other")
	_, err = te.m.Create(bg, CreateRequest{Agent: "claude", Workspace: ws, Mode: ModeReview,
		Mounts: []backend.Mount{{Source: other, Destination: "/data"}}})
	if e := wantCode(t, err, CodeInvalid); !strings.Contains(e.Message, "only read-only extra mounts") || !strings.Contains(e.Hint, ":ro") {
		t.Errorf("error %+v", e)
	}
	_, err = te.m.Create(bg, CreateRequest{Agent: "claude", Workspace: ws, Mode: "bogus"})
	if e := wantCode(t, err, CodeInvalid); !strings.Contains(e.Hint, "review") {
		t.Errorf("hint %q", e.Hint)
	}
	if total, _ := te.m.Counts(); total != 0 {
		t.Fatalf("%d sandboxes", total)
	}

	// A read-only extra mount in the workspace and a shadow folder are
	// allowed. The diff ignores both paths.
	sb := te.create(CreateRequest{Agent: "claude", Workspace: ws, Mode: ModeReview, Shadows: []string{"node_modules"},
		Mounts: []backend.Mount{{Source: other, Destination: ws + "/data", ReadOnly: true}}})
	real, _ := filepath.EvalSymlinks(ws)
	if sb.Mode != ModeReview || len(sb.Mounts) != 2 || sb.Mounts[0] != (backend.Mount{Source: real, Destination: ws, ReadOnly: true, Review: true}) {
		t.Fatalf("mounts %+v", sb.Mounts)
	}
	if !sb.Mounts[1].ReadOnly || sb.Mounts[1].Review {
		t.Fatalf("extra mount %+v", sb.Mounts[1])
	}
	if len(sb.GitDirs) != 0 || sb.Workdir != ws || sb.Workspace != ws {
		t.Fatalf("git dirs %v, workdir %q, workspace %q", sb.GitDirs, sb.Workdir, sb.Workspace)
	}
	if sb.Review == nil || sb.Review.Pending != 0 || sb.Review.Applied != nil {
		t.Fatalf("review state %+v", sb.Review)
	}
	g := te.drv.guest(sb.ID)
	g.setForward(reviewFeatures, nil)
	te.mustOp(te.m.Start(bg, sb.Name))
	spec := te.drv.spec(sb.ID)
	want := guestproto.ReviewConfig{Path: ws, Upper: guestproto.ReviewUpperDir, UserXattr: true}
	if spec.Guest.Review == nil || *spec.Guest.Review != want {
		t.Fatalf("guest review config %+v", spec.Guest.Review)
	}
	if spec.ReviewPrune != nil {
		t.Fatalf("prune list %+v", spec.ReviewPrune)
	}
	g.upper.file("node_modules/x.js", "x\n")
	g.upper.put(guestproto.ReviewEntry{Path: "data", Type: guestproto.ReviewDirectory, Mode: 0o755}, nil)
	g.upper.file("new.txt", "new\n")
	d, err := te.m.Diff(bg, sb.Name, DiffOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := changePaths(d); !slices.Equal(got, []string{"new.txt"}) {
		t.Fatalf("changes %v", got)
	}

	// A sandbox in another mode gets no review configuration.
	direct := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "direct")})
	te.mustOp(te.m.Start(bg, direct.Name))
	if spec := te.drv.spec(direct.ID); spec.Guest.Review != nil || spec.ReviewPrune != nil || direct.Review != nil {
		t.Fatalf("direct sandbox: %+v %+v %+v", spec.Guest.Review, spec.ReviewPrune, direct.Review)
	}
}

func TestReviewLinkedWorktree(t *testing.T) {
	te := newTestEnv(t)
	repo, wt := makeLinkedWorktree(t)
	sb := te.create(CreateRequest{Agent: "shell", Workspace: wt, Mode: ModeReview})
	common := filepath.Join(repo, ".git")
	if len(sb.Mounts) != 2 || !sb.Mounts[0].Review || sb.Mounts[1] != (backend.Mount{Source: common, Destination: common, ReadOnly: true}) {
		t.Fatalf("mounts %+v", sb.Mounts)
	}
	if len(sb.GitDirs) != 0 {
		t.Fatalf("git dirs %v", sb.GitDirs)
	}
	if !slices.ContainsFunc(sb.Warnings, func(w string) bool {
		return strings.Contains(w, "git commit does not work in review mode") && strings.Contains(w, common)
	}) {
		t.Fatalf("warnings %v", sb.Warnings)
	}

	// --worktree in review mode.
	repo2 := gitRepo(t, "app")
	sb2 := te.create(CreateRequest{Agent: "claude", Workspace: repo2, Mode: ModeReview, Worktree: "feature-r"})
	wt2 := repo2 + ".worktrees/feature-r"
	if sb2.Mode != ModeReview || sb2.Workspace != wt2 || sb2.Name != "claude-feature-r" {
		t.Fatalf("sandbox %+v", sb2)
	}
	if len(sb2.Mounts) != 2 || !sb2.Mounts[0].Review || sb2.Mounts[0].Destination != wt2 ||
		sb2.Mounts[1].Destination != filepath.Join(repo2, ".git") || !sb2.Mounts[1].ReadOnly {
		t.Fatalf("mounts %+v", sb2.Mounts)
	}
	if _, err := os.Stat(filepath.Join(wt2, "a.txt")); err != nil {
		t.Fatal(err)
	}
	// The same worktree again: the same sandbox.
	if o := te.mustOp(te.m.Create(bg, CreateRequest{Agent: "claude", Workspace: repo2, Mode: ModeReview, Worktree: "feature-r"})); o.Sandbox.ID != sb2.ID {
		t.Fatal("no reuse for the same worktree")
	}
}

func TestReviewReuseKey(t *testing.T) {
	te := newTestEnv(t)
	ws := workspaceDir(t, "proj")
	sb := te.create(CreateRequest{Agent: "claude", Workspace: ws, Mode: ModeReview})
	if o := te.mustOp(te.m.Create(bg, CreateRequest{Agent: "claude", Workspace: ws, Mode: ModeReview})); o.Sandbox.ID != sb.ID {
		t.Fatal("no reuse in review mode")
	}
	// Direct mode on the same workspace is another sandbox.
	direct := te.create(CreateRequest{Agent: "claude", Workspace: ws})
	if direct.ID == sb.ID || direct.Mode != ModeDirect {
		t.Fatalf("direct sandbox %+v", direct)
	}
	if o := te.mustOp(te.m.Create(bg, CreateRequest{Agent: "claude", Workspace: ws, Mode: ModeDirect})); o.Sandbox.ID != direct.ID {
		t.Fatal("no reuse in direct mode")
	}
	// The name of the sandbox in review mode, in another mode.
	_, err := te.m.Create(bg, CreateRequest{Agent: "claude", Workspace: ws, Name: sb.Name})
	wantCode(t, err, CodeConflict)
	// The name in review mode for the same workspace: the same sandbox.
	if o := te.mustOp(te.m.Create(bg, CreateRequest{Agent: "claude", Workspace: ws, Mode: ModeReview, Name: sb.Name})); o.Sandbox.ID != sb.ID {
		t.Fatal("no reuse by name")
	}
}

// seenOf returns the expect items of the changes of d: the digests that a
// client saw.
func seenOf(d *review.Diff) []review.Expect {
	var ex []review.Expect
	for _, c := range d.Changes {
		ex = append(ex, review.Expect{Path: c.Path, OldDigest: c.OldDigest, NewDigest: c.NewDigest})
	}
	return ex
}

// TestReviewPatchExpect checks that a patch with the digests of a diff
// shows only the changes of that diff. The guest reads again for the
// patch, so a change of the sandbox after the diff gives a conflict and no
// patch: the user never sees content that an apply with the same digests
// does not write.
func TestReviewPatchExpect(t *testing.T) {
	te := newTestEnv(t)
	sb, _, u := reviewBox(te, "proj")
	u.file("a.txt", "hello\nworld\n")
	d, err := te.m.Diff(bg, sb.Name, DiffOptions{Paths: []string{"a.txt"}})
	if err != nil {
		t.Fatal(err)
	}
	seen := seenOf(d)
	p := readPatch(t, te, sb.Name, PatchOptions{Paths: []string{"a.txt"}, Expect: seen})
	if !strings.Contains(p, "+world") {
		t.Fatalf("patch:\n%s", p)
	}

	// The sandbox changes the file after the diff.
	u.file("a.txt", "hello\nother\n")
	_, err = te.m.Patch(bg, sb.Name, PatchOptions{Paths: []string{"a.txt"}, Expect: seen})
	if e := wantCode(t, err, CodeConflict); !strings.Contains(e.Message, `"a.txt"`) {
		t.Errorf("message %q", e.Message)
	}
	// A change that the client did not see.
	u.file("new.txt", "new\n")
	_, err = te.m.Patch(bg, sb.Name, PatchOptions{Expect: seen})
	wantCode(t, err, CodeConflict)
	// A bad expect list.
	_, err = te.m.Patch(bg, sb.Name, PatchOptions{Expect: []review.Expect{{Path: "../x"}}})
	wantCode(t, err, CodeInvalid)
	// With no expect items, the patch shows the changes of now.
	p = readPatch(t, te, sb.Name, PatchOptions{Paths: []string{"a.txt"}})
	if !strings.Contains(p, "+other") {
		t.Fatalf("patch:\n%s", p)
	}
}

// TestReviewPatchBinary checks the binary content of a patch, and the
// object IDs of a host repository with SHA-256.
func TestReviewPatchBinary(t *testing.T) {
	te := newTestEnv(t)
	sb, ws, u := reviewBox(te, "proj")
	u.file("new.bin", "a\x00b")
	p := readPatch(t, te, sb.Name, PatchOptions{})
	if !strings.Contains(p, "\nBinary files /dev/null and b/new.bin differ\n") || strings.Contains(p, "GIT binary patch") {
		t.Errorf("patch:\n%s", p)
	}
	p = readPatch(t, te, sb.Name, PatchOptions{Binary: true})
	if !strings.Contains(p, "\nindex "+strings.Repeat("0", 40)+"..") || !strings.Contains(p, "\nGIT binary patch\nliteral 3\n") {
		t.Errorf("patch:\n%s", p)
	}
	if err := os.MkdirAll(filepath.Join(ws, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeText(t, filepath.Join(ws, ".git", "HEAD"), "ref: refs/heads/main\n")
	writeText(t, filepath.Join(ws, ".git", "config"), "[extensions]\n\tobjectFormat = sha256\n")
	p = readPatch(t, te, sb.Name, PatchOptions{Binary: true})
	if !strings.Contains(p, "\nindex "+strings.Repeat("0", 64)+"..") {
		t.Errorf("patch:\n%s", p)
	}
}

// TestReviewGitPrivate checks that the changes in the .git folder of the
// sandbox do not count, and that the diff tells the number of commits.
func TestReviewGitPrivate(t *testing.T) {
	te := newTestEnv(t)
	sb, ws, u := reviewBox(te, "proj")
	body := "tree 4b825dc642cb6eb9a060e54bf8d69288fbee4904\nauthor A <a> 0 +0000\ncommitter A <a> 0 +0000\n\nwork\n"
	body = "commit " + strconv.Itoa(len(body)) + "\x00" + body
	id := fmt.Sprintf("%x", sha1.Sum([]byte(body)))
	var z bytes.Buffer
	zw := zlib.NewWriter(&z)
	_, _ = io.WriteString(zw, body)
	_ = zw.Close()
	u.file(".git/objects/"+id[:2]+"/"+id[2:], z.String())
	u.file(".git/refs/heads/main", id+"\n")

	// Only the Git data changed: no change waits, and apply has no work.
	d, err := te.m.Diff(bg, sb.Name, DiffOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Changes) != 0 || d.Git.Commits != 1 || d.Git.CommitsUnknown || d.Git.Changes == 0 {
		t.Fatalf("changes %v, Git %+v", changePaths(d), d.Git)
	}
	if r := te.get(sb.Name).Review; r == nil || r.Pending != 0 {
		t.Errorf("review summary %+v", r)
	}
	u.file("a.txt", "hello\nworld\n")
	res, err := te.m.Apply(bg, sb.Name, review.ApplyRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Applied != 1 || res.Refused != 0 || len(res.Items) != 1 || res.Git.Commits != 1 {
		t.Errorf("apply %+v", res)
	}
	if _, err := os.Lstat(filepath.Join(ws, ".git")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("apply wrote the Git data: %v", err)
	}
	// With the option, the diff has the entries, and each is refused.
	d, err = te.m.Diff(bg, sb.Name, DiffOptions{Git: true})
	if err != nil {
		t.Fatal(err)
	}
	if c := findChange(d, ".git/refs/heads/main"); c.Refused == "" {
		t.Errorf("change %+v", c)
	}
	if r := te.get(sb.Name).Review; r.Pending != 0 {
		t.Errorf("pending %d", r.Pending)
	}
}

// TestReviewIgnored checks that the changes of ignored paths are only a
// count, and that a request can select them.
func TestReviewIgnored(t *testing.T) {
	te := newTestEnv(t)
	sb, ws, u := reviewBox(te, "proj")
	writeText(t, filepath.Join(ws, ".gitignore"), "node_modules/\n")
	u.file("a.txt", "hello\nworld\n")
	u.file("node_modules/p/index.js", "x\n")
	u.file("node_modules/q.js", "y\n")
	d, err := te.m.Diff(bg, sb.Name, DiffOptions{Stat: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := changePaths(d); !slices.Equal(got, []string{"a.txt"}) || d.Ignored.Changes == 0 ||
		len(d.Ignored.Paths) != 1 || d.Ignored.Paths[0].Path != "node_modules" {
		t.Fatalf("changes %v, ignored %+v", got, d.Ignored)
	}
	if r := te.get(sb.Name).Review; r.Pending != 1 {
		t.Errorf("pending %d", r.Pending)
	}
	if p := readPatch(t, te, sb.Name, PatchOptions{}); strings.Contains(p, "node_modules") || !strings.Contains(p, "+world") {
		t.Errorf("patch:\n%s", p)
	}
	if p := readPatch(t, te, sb.Name, PatchOptions{Ignored: true}); !strings.Contains(p, "node_modules/p/index.js") {
		t.Errorf("patch:\n%s", p)
	}
	res, err := te.m.Apply(bg, sb.Name, review.ApplyRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Applied != 1 || res.Ignored.Changes != d.Ignored.Changes {
		t.Errorf("apply %+v", res)
	}
	if _, err := os.Lstat(filepath.Join(ws, "node_modules")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("apply wrote an ignored path: %v", err)
	}
	// A path that names an ignored file selects it.
	if res, err = te.m.Apply(bg, sb.Name, review.ApplyRequest{Paths: []string{"node_modules/q.js"}}); err != nil {
		t.Fatal(err)
	}
	if got := readText(t, filepath.Join(ws, "node_modules", "q.js")); got != "y\n" {
		t.Errorf("q.js %q, result %+v", got, res)
	}
	if res, err = te.m.Apply(bg, sb.Name, review.ApplyRequest{Ignored: true}); err != nil {
		t.Fatal(err)
	}
	if got := readText(t, filepath.Join(ws, "node_modules", "p", "index.js")); got != "x\n" || res.Ignored.Changes != 0 {
		t.Errorf("index.js %q, result %+v", got, res)
	}
}

func TestReviewDiffPatchApply(t *testing.T) {
	te := newTestEnv(t)
	ch, cancel := te.bus.Subscribe(events.Filter{Types: []string{events.TypeReview}})
	defer cancel()
	sb, ws, u := reviewBox(te, "proj")
	u.file("a.txt", "hello\nworld\n")
	u.file("src/new.go", "package main\n")
	u.whiteout("b.txt")

	d, err := te.m.Diff(bg, sb.Name, DiffOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := changePaths(d); !slices.Equal(got, []string{"a.txt", "b.txt", "src", "src/new.go"}) {
		t.Fatalf("changes %v", got)
	}
	for p, k := range map[string]review.Kind{"a.txt": review.KindModified, "b.txt": review.KindDeleted, "src/new.go": review.KindAdded} {
		if c := findChange(d, p); c.Kind != k {
			t.Errorf("%s: kind %s, want %s", p, c.Kind, k)
		}
	}
	got := te.get(sb.Name).Review
	if got == nil || got.Pending != 4 || got.Folders != 1 || got.CheckedAt.IsZero() || got.Applied != nil {
		t.Fatalf("review summary %+v", got)
	}
	if _, err := os.Stat(filepath.Join(te.paths.SandboxDataDir(sb.ID), reviewStateFile)); err != nil {
		t.Fatalf("review state file: %v", err)
	}

	// A path filter, with an absolute path, and the line counts.
	d, err = te.m.Diff(bg, sb.Name, DiffOptions{Paths: []string{ws + "/src/"}, Stat: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := changePaths(d); !slices.Equal(got, []string{"src", "src/new.go"}) {
		t.Fatalf("filtered changes %v", got)
	}
	if c := findChange(d, "src/new.go"); c.LinesAdded != 1 {
		t.Errorf("lines added %d", c.LinesAdded)
	}
	if got := te.get(sb.Name).Review.Pending; got != 4 {
		t.Errorf("a filtered diff changed the pending count to %d", got)
	}

	// The patch.
	p := readPatch(t, te, sb.Name, PatchOptions{Context: review.DefaultContext})
	for _, want := range []string{"diff --git a/a.txt b/a.txt", "+world", "+package main", "deleted file"} {
		if !strings.Contains(p, want) {
			t.Errorf("the patch has no %q:\n%s", want, p)
		}
	}
	p = readPatch(t, te, sb.Name, PatchOptions{Paths: []string{"a.txt"}})
	if !strings.Contains(p, "+world") || strings.Contains(p, "new.go") {
		t.Errorf("filtered patch:\n%s", p)
	}

	// A dry run changes nothing.
	res, err := te.m.Apply(bg, sb.Name, review.ApplyRequest{Paths: []string{"a.txt"}, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if !res.DryRun || res.Applied != 1 || readText(t, filepath.Join(ws, "a.txt")) != "hello\n" {
		t.Fatalf("dry run %+v", res)
	}
	if evs := reviewEvents(ch, 100*time.Millisecond); len(evs) != 0 {
		t.Fatalf("events of a dry run %+v", evs)
	}

	// Apply one change.
	res, err = te.m.Apply(bg, sb.Name, review.ApplyRequest{Paths: []string{ws + "/a.txt"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Applied != 1 || readText(t, filepath.Join(ws, "a.txt")) != "hello\nworld\n" {
		t.Fatalf("apply %+v", res)
	}
	if evs := reviewEvents(ch, 200*time.Millisecond); len(evs) != 1 || evs[0] != (events.Review{Sandbox: sb.Name, Action: events.ReviewActionApply, Applied: 1}) {
		t.Fatalf("events %+v", evs)
	}
	got = te.get(sb.Name).Review
	if got.Pending != 3 || got.AppliedAt.IsZero() {
		t.Fatalf("review summary %+v", got)
	}
	if _, ok := te.reviewRecords(sb.ID).Applied["a.txt"]; !ok {
		t.Fatal("no record of the applied change")
	}

	// Discard one change.
	res, err = te.m.Apply(bg, sb.Name, review.ApplyRequest{Paths: []string{"b.txt"}, Discard: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Applied != 1 || readText(t, filepath.Join(ws, "b.txt")) != "old\n" {
		t.Fatalf("discard %+v", res)
	}
	if evs := reviewEvents(ch, 200*time.Millisecond); len(evs) != 1 || evs[0] != (events.Review{Sandbox: sb.Name, Action: events.ReviewActionDiscard, Discarded: 1}) {
		t.Fatalf("events %+v", evs)
	}
	d, err = te.m.Diff(bg, sb.Name, DiffOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := changePaths(d); !slices.Equal(got, []string{"src", "src/new.go"}) || d.Discarded != 1 {
		t.Fatalf("changes %v, discarded %d", got, d.Discarded)
	}
	if got := te.get(sb.Name).Review.Pending; got != 2 {
		t.Errorf("pending %d", got)
	}

	// A conflict: the host file changed after the sandbox read it.
	writeText(t, filepath.Join(ws, "c.txt"), "host\n")
	u.fileAt("c.txt", "sandbox\n", time.Now().Add(-time.Hour).UnixNano())
	res, err = te.m.Apply(bg, sb.Name, review.ApplyRequest{Paths: []string{"c.txt"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Conflicts != 1 || res.Applied != 0 || readText(t, filepath.Join(ws, "c.txt")) != "host\n" {
		t.Fatalf("conflict %+v", res)
	}
	if evs := reviewEvents(ch, 200*time.Millisecond); len(evs) != 1 || evs[0].Conflicts != 1 || evs[0].Applied != 0 {
		t.Fatalf("events %+v", evs)
	}
	res, err = te.m.Apply(bg, sb.Name, review.ApplyRequest{Paths: []string{"c.txt"}, Overwrite: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Applied != 1 || readText(t, filepath.Join(ws, "c.txt")) != "sandbox\n" {
		t.Fatalf("overwrite %+v", res)
	}

	// A path that selects no change.
	_, err = te.m.Apply(bg, sb.Name, review.ApplyRequest{Paths: []string{"nothing.txt"}})
	if e := wantCode(t, err, CodeInvalid); !strings.Contains(e.Message, "no change") {
		t.Errorf("message %q", e.Message)
	}

	// The next start gets the prune list, and the next diff forgets the
	// records of the entries that left the upper layer.
	te.mustOp(te.m.Stop(bg, sb.Name, time.Second))
	te.mustOp(te.m.Start(bg, sb.Name))
	var pruned []string
	for _, it := range te.drv.spec(sb.ID).ReviewPrune {
		pruned = append(pruned, it.Path)
	}
	if !slices.Equal(pruned, []string{"a.txt", "b.txt", "c.txt"}) {
		t.Fatalf("prune list %v", pruned)
	}
	if u.has("a.txt") || u.has("b.txt") || u.has("c.txt") || !u.has("src/new.go") {
		t.Fatalf("upper layer after the prune: %+v", u.list())
	}
	d, err = te.m.Diff(bg, sb.Name, DiffOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := changePaths(d); !slices.Equal(got, []string{"src", "src/new.go"}) {
		t.Fatalf("changes %v", got)
	}
	if st := te.reviewRecords(sb.ID); len(st.Applied) != 0 || len(st.Discarded) != 0 {
		t.Fatalf("records after the prune %+v", st)
	}

	// Apply all changes.
	res, err = te.m.Apply(bg, sb.Name, review.ApplyRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Applied != 2 || readText(t, filepath.Join(ws, "src", "new.go")) != "package main\n" {
		t.Fatalf("apply all %+v", res)
	}
	if got := te.get(sb.Name).Review.Pending; got != 0 {
		t.Errorf("pending %d", got)
	}
}

func TestReviewStopped(t *testing.T) {
	te := newTestEnv(t, withReviewReader)
	sb, ws, u := reviewBox(te, "proj")
	u.file("a.txt", "hello\nworld\n")
	te.mustOp(te.m.Stop(bg, sb.Name, time.Second))
	guestLists, _ := u.counts()
	if guestLists != 1 {
		t.Fatalf("%d lists before the stop", guestLists)
	}
	guestOps := len(te.drv.guest(sb.ID).ops(guestproto.OpReviewList))

	d, err := te.m.Diff(bg, sb.Name, DiffOptions{Stat: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := changePaths(d); !slices.Equal(got, []string{"a.txt"}) {
		t.Fatalf("changes %v", got)
	}
	if te.rr.lists.Load() != 1 || te.rr.gets.Load() == 0 {
		t.Fatalf("driver lists %d, gets %d", te.rr.lists.Load(), te.rr.gets.Load())
	}
	p := readPatch(t, te, sb.Name, PatchOptions{})
	if !strings.Contains(p, "+world") {
		t.Fatalf("patch:\n%s", p)
	}
	res, err := te.m.Apply(bg, sb.Name, review.ApplyRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Applied != 1 || readText(t, filepath.Join(ws, "a.txt")) != "hello\nworld\n" {
		t.Fatalf("apply %+v", res)
	}
	if got := te.get(sb.Name); got.State != StateStopped || got.Review.Pending != 0 {
		t.Fatalf("sandbox %s, review %+v", got.State, got.Review)
	}
	if guestLists2, _ := u.counts(); guestLists2 != guestLists+4 {
		// The driver lists use the same fake upper layer: one for the diff,
		// one for the patch and two for the apply. The first list of the
		// apply gives the paths for the checkpoint, and the apply compares
		// again after the checkpoint.
		t.Fatalf("%d lists", guestLists2)
	}
	if len(te.drv.guest(sb.ID).ops(guestproto.OpReviewList)) != guestOps {
		t.Fatal("a guest call while the sandbox was stopped")
	}
	te.mustOp(te.m.Start(bg, sb.Name))
	if prune := te.drv.spec(sb.ID).ReviewPrune; len(prune) != 1 || prune[0].Path != "a.txt" {
		t.Fatalf("prune list %+v", prune)
	}
}

func TestReviewStoppedNoReader(t *testing.T) {
	te := newTestEnv(t)
	sb, _, u := reviewBox(te, "proj")
	u.file("a.txt", "hello\nworld\n")
	te.mustOp(te.m.Stop(bg, sb.Name, time.Second))
	_, err := te.m.Diff(bg, sb.Name, DiffOptions{})
	if e := wantCode(t, err, CodeConflict); !strings.Contains(e.Hint, "sandpit start "+sb.Name) || !strings.Contains(e.Message, "cannot read the changes of a stopped sandbox") {
		t.Errorf("error %+v", e)
	}
	_, err = te.m.Patch(bg, sb.Name, PatchOptions{})
	wantCode(t, err, CodeConflict)
	_, err = te.m.Apply(bg, sb.Name, review.ApplyRequest{})
	wantCode(t, err, CodeConflict)
	// The summary of the stop stays.
	if got := te.get(sb.Name).Review; got.Pending != 1 {
		t.Fatalf("review summary %+v", got)
	}
}

func TestReviewErrors(t *testing.T) {
	te := newTestEnv(t)
	_, err := te.m.Diff(bg, "nobody", DiffOptions{})
	wantCode(t, err, CodeNotFound)

	direct := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "direct")})
	_, err = te.m.Diff(bg, direct.Name, DiffOptions{})
	if e := wantCode(t, err, CodeInvalid); !strings.Contains(e.Message, "not in review mode") || !strings.Contains(e.Hint, "--mode review") {
		t.Errorf("error %+v", e)
	}
	_, err = te.m.Patch(bg, direct.Name, PatchOptions{})
	wantCode(t, err, CodeInvalid)
	_, err = te.m.Apply(bg, direct.Name, review.ApplyRequest{})
	wantCode(t, err, CodeInvalid)

	// An old guest agent with no review feature.
	old, _, _ := reviewBox(te, "old", guestproto.FeaturePortForward)
	_, err = te.m.Diff(bg, old.Name, DiffOptions{})
	if e := wantCode(t, err, CodeUnavailable); !strings.Contains(e.Hint, "sandpit stop "+old.Name) {
		t.Errorf("error %+v", e)
	}

	sb, ws, u := reviewBox(te, "proj")
	u.file("a.txt", "hello\nworld\n")
	for _, p := range []string{"", "../x", "a/../../x", "/elsewhere/x", ws + "/../x", "a\x00b", ws + "x/y"} {
		_, err = te.m.Diff(bg, sb.Name, DiffOptions{Paths: []string{p}})
		wantCode(t, err, CodeInvalid)
		_, err = te.m.Apply(bg, sb.Name, review.ApplyRequest{Paths: []string{p}})
		wantCode(t, err, CodeInvalid)
	}
	_, err = te.m.Apply(bg, sb.Name, review.ApplyRequest{Paths: make([]string, review.MaxApplyPaths+1)})
	wantCode(t, err, CodeInvalid)
	for _, n := range []int{-1, review.MaxContext + 1} {
		_, err = te.m.Patch(bg, sb.Name, PatchOptions{Context: n})
		wantCode(t, err, CodeInvalid)
	}
	// "." and the workspace select all changes.
	for _, p := range []string{".", ws, ws + "/"} {
		d, err := te.m.Diff(bg, sb.Name, DiffOptions{Paths: []string{p}})
		if err != nil || len(d.Changes) != 1 {
			t.Fatalf("path %q: %v %+v", p, err, d)
		}
	}

	// The guest refuses the list. Its text is cleaned.
	u.set(func(u *fakeUpper) { u.listFail = "no upper layer\x1b[2J" })
	_, err = te.m.Diff(bg, sb.Name, DiffOptions{})
	if e := wantCode(t, err, CodeUnavailable); strings.Contains(e.Message, "\x1b") || !strings.Contains(e.Message, "no upper layer") {
		t.Errorf("message %q", e.Message)
	}
	// The list ends before its last batch.
	u.set(func(u *fakeUpper) { u.listFail, u.cut = "", true })
	_, err = te.m.Diff(bg, sb.Name, DiffOptions{})
	if e := wantCode(t, err, CodeInternal); !strings.Contains(e.Message, "list the changes") {
		t.Errorf("message %q", e.Message)
	}
	// A list that is not complete: apply needs the paths.
	u.set(func(u *fakeUpper) { u.cut, u.truncated = false, true })
	d, err := te.m.Diff(bg, sb.Name, DiffOptions{})
	if err != nil || !d.Truncated {
		t.Fatalf("truncated diff: %v %+v", err, d)
	}
	_, err = te.m.Apply(bg, sb.Name, review.ApplyRequest{})
	if e := wantCode(t, err, CodeInvalid); !strings.Contains(e.Hint, "Name the paths") {
		t.Errorf("error %+v", e)
	}
	if res, err := te.m.Apply(bg, sb.Name, review.ApplyRequest{Paths: []string{"a.txt"}}); err != nil || res.Applied != 1 {
		t.Fatalf("apply with a path: %v %+v", err, res)
	}
	// A cancelled context.
	ctx, cancelCtx := context.WithCancel(bg)
	cancelCtx()
	_, err = te.m.Diff(ctx, sb.Name, DiffOptions{})
	wantCode(t, err, CodeUnavailable)
}

func TestReviewPendingAtStopAndRemove(t *testing.T) {
	te := newTestEnv(t)
	sb, _, u := reviewBox(te, "proj")
	u.file("a.txt", "hello\nworld\n")
	u.file("new.txt", "new\n")

	// A stop with a timeout of 0 lists nothing.
	te.mustOp(te.m.Stop(bg, sb.Name, 0))
	if lists, _ := u.counts(); lists != 0 {
		t.Fatalf("%d lists", lists)
	}
	if got := te.get(sb.Name).Review; got.Pending != 0 {
		t.Fatalf("review summary %+v", got)
	}
	te.mustOp(te.m.Start(bg, sb.Name))
	te.mustOp(te.m.Stop(bg, sb.Name, time.Second))
	if lists, _ := u.counts(); lists != 1 {
		t.Fatalf("%d lists", lists)
	}
	got := te.get(sb.Name).Review
	if got.Pending != 2 || got.CheckedAt.IsZero() {
		t.Fatalf("review summary %+v", got)
	}

	op := te.mustOp(te.m.Remove(bg, sb.Name, false))
	want := "At the last check, sandbox " + sb.Name + " had 2 changes in review mode that you did not apply."
	if op.Sandbox == nil || !slices.ContainsFunc(op.Sandbox.Warnings, func(w string) bool { return strings.HasPrefix(w, want) }) {
		t.Fatalf("remove operation %+v", op.Sandbox)
	}
	if _, err := os.Stat(te.paths.SandboxDataDir(sb.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the data folder stays: %v", err)
	}

	// No warning with no changes.
	sb2, _, _ := reviewBox(te, "clean")
	te.mustOp(te.m.Stop(bg, sb2.Name, time.Second))
	op = te.mustOp(te.m.Remove(bg, sb2.Name, false))
	if op.Sandbox != nil && slices.ContainsFunc(op.Sandbox.Warnings, func(w string) bool { return strings.Contains(w, "review mode") }) {
		t.Fatalf("warnings %v", op.Sandbox.Warnings)
	}
	if w := reviewRemoveWarning(&Sandbox{Name: "x", Mode: ModeReview, Review: &review.State{Pending: 1}}); !strings.Contains(w, "had 1 change in") {
		t.Errorf("warning %q", w)
	}
}

func TestReviewStateRoundTrip(t *testing.T) {
	te := newTestEnv(t)
	sb, ws, u := reviewBox(te, "proj")
	u.file("a.txt", "hello\nworld\n")
	u.file("new.txt", "new\n")
	if _, err := te.m.Diff(bg, sb.Name, DiffOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := te.m.Apply(bg, sb.Name, review.ApplyRequest{Paths: []string{"a.txt"}}); err != nil {
		t.Fatal(err)
	}
	before := te.get(sb.Name).Review
	te.mustOp(te.m.Stop(bg, sb.Name, 0))

	// The state file has only the summary.
	data, err := os.ReadFile(filepath.Join(te.paths.SandboxDataDir(sb.ID), stateFileName))
	if err != nil {
		t.Fatal(err)
	}
	var f stateFile
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatal(err)
	}
	if f.Sandbox.Review == nil || f.Sandbox.Review.Pending != 1 || f.Sandbox.Review.Applied != nil || bytes.Contains(data, []byte(`"applied"`)) {
		t.Fatalf("state file review %+v", f.Sandbox.Review)
	}

	te.reopen()
	after := te.get(sb.Name).Review
	if after.Pending != before.Pending || !after.AppliedAt.Equal(before.AppliedAt) || !after.CheckedAt.Equal(before.CheckedAt) || after.Applied != nil {
		t.Fatalf("summary after reopen %+v, before %+v", after, before)
	}
	if _, ok := te.reviewRecords(sb.ID).Applied["a.txt"]; !ok {
		t.Fatal("the records are lost")
	}
	te.drv.guest(sb.ID).setForward(reviewFeatures, nil)
	te.mustOp(te.m.Start(bg, sb.Name))
	if prune := te.drv.spec(sb.ID).ReviewPrune; len(prune) != 1 || prune[0].Path != "a.txt" || prune[0].Type != guestproto.ReviewFile {
		t.Fatalf("prune list %+v", prune)
	}
	te.mustOp(te.m.Stop(bg, sb.Name, 0))

	// A review state file that is not valid: the summary of the state
	// file stays, and the records are lost.
	writeText(t, filepath.Join(te.paths.SandboxDataDir(sb.ID), reviewStateFile), "{bad")
	te.reopen()
	if got := te.get(sb.Name); got.Review == nil || got.Review.Pending != before.Pending || got.Mode != ModeReview || got.Workspace != ws {
		t.Fatalf("sandbox after a bad review file %+v", got)
	}
	if st := te.reviewRecords(sb.ID); len(st.Applied) != 0 {
		t.Fatalf("records %+v", st)
	}

	// The checks of the state file.
	base := f
	cases := []struct {
		name string
		edit func(sb *Sandbox)
	}{
		{"writable review mount", func(sb *Sandbox) { sb.Mounts[0].ReadOnly = false }},
		{"writable extra mount", func(sb *Sandbox) {
			sb.Mounts = append(sb.Mounts, backend.Mount{Source: "/tmp", Destination: "/data"})
		}},
		{"review mount not first", func(sb *Sandbox) {
			sb.Mounts = append([]backend.Mount{{Source: "/tmp", Destination: "/data", ReadOnly: true}}, sb.Mounts...)
		}},
		{"no review mount", func(sb *Sandbox) { sb.Mounts[0].Review = false }},
		{"review mount at another path", func(sb *Sandbox) { sb.Mounts[0].Destination = "/elsewhere" }},
		{"negative pending", func(sb *Sandbox) { sb.Review = &review.State{Pending: -1} }},
		{"negative folders", func(sb *Sandbox) { sb.Review = &review.State{Folders: -1} }},
		{"direct mode with a review state", func(sb *Sandbox) { sb.Mode = ModeDirect; sb.Mounts[0].Review = false }},
		{"direct mode with a review mount", func(sb *Sandbox) { sb.Mode = ModeDirect; sb.Review = nil }},
	}
	encode := func(edit func(*Sandbox)) []byte {
		c := cloneSandbox(base.Sandbox)
		if edit != nil {
			edit(c)
		}
		b, err := json.Marshal(stateFile{Version: base.Version, Sandbox: c, Agent: base.Agent})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	if _, _, err := parseState(encode(nil), sb.ID); err != nil {
		t.Fatalf("the state file: %v", err)
	}
	for _, c := range cases {
		if _, _, err := parseState(encode(c.edit), sb.ID); err == nil {
			t.Errorf("%s: no error", c.name)
		}
	}
}

func TestReviewStateFile(t *testing.T) {
	st := &review.State{
		Applied:   map[string]review.Record{"a.txt": {Type: guestproto.ReviewFile, Guest: "sha256:" + strings.Repeat("a", 64)}},
		Discarded: map[string]review.Record{"b": {Type: guestproto.ReviewWhiteout}},
		Pending:   3,
	}
	data, err := json.Marshal(reviewStateData{Version: reviewStateVersion, State: st})
	if err != nil {
		t.Fatal(err)
	}
	got, err := parseReviewState(data)
	if err != nil || got.Pending != 3 || len(got.Applied) != 1 || len(got.Discarded) != 1 {
		t.Fatalf("%v %+v", err, got)
	}
	for _, bad := range []string{
		`{bad`,
		`{"version":2,"state":{}}`,
		`{"version":1}`,
		`{"version":1,"state":{"pending":-1}}`,
		`{"version":1,"state":{"applied":{"../x":{"type":"file"}}}}`,
		`{"version":1,"state":{"discarded":{"a//b":{"type":"file"}}}}`,
	} {
		if _, err := parseReviewState([]byte(bad)); err == nil {
			t.Errorf("%s: no error", bad)
		}
	}
	dir := realTempDir(t)
	if _, err := readReviewState(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing file: %v", err)
	}
}

func TestReviewPaths(t *testing.T) {
	mt := backend.Mount{Source: "/real/proj", Destination: "/home/u/proj", ReadOnly: true, Review: true}
	got, xerr := reviewPaths(mt, []string{"a.txt", "/home/u/proj/src/", "/real/proj/b", "/home/u/proj", ".", "dir/"})
	if xerr != nil {
		t.Fatal(xerr)
	}
	if want := []string{"a.txt", "src", "b", ".", ".", "dir/"}; !slices.Equal(got, want) {
		t.Fatalf("paths %q, want %q", got, want)
	}
	if got, xerr := reviewPaths(mt, nil); xerr != nil || got != nil {
		t.Fatalf("no paths: %v %v", got, xerr)
	}
	for _, bad := range []string{"", "/home/u/projx/a", "/home/u", "../a", "a/../b", "a\x00", "/real/proj/../x"} {
		if _, xerr := reviewPaths(mt, []string{bad}); xerr == nil || xerr.Code != CodeInvalid {
			t.Errorf("%q: %v", bad, xerr)
		}
	}
}

// TestReviewPathsWindows checks the host paths that an API client on
// Windows sends.
func TestReviewPathsWindows(t *testing.T) {
	setHostOS(t, "windows")
	// The workspace is at D:\link\proj, a link to C:\Real\proj.
	mt := backend.Mount{Source: `C:\Real\proj`, Destination: "/d/link/proj", ReadOnly: true, Review: true}
	got, xerr := reviewPaths(mt, []string{`D:\link\proj\src\a.txt`, `d:/link/proj/b`, `C:\Real\proj\c`, `c:\Real\proj`, `D:\link\proj\x\..\y`, "/d/link/proj/e", "sub/f"})
	if xerr != nil {
		t.Fatal(xerr)
	}
	if want := []string{"src/a.txt", "b", "c", ".", "y", "e", "sub/f"}; !slices.Equal(got, want) {
		t.Fatalf("paths %q, want %q", got, want)
	}
	for _, bad := range []string{`D:\link\projx\a`, `D:\link`, `D:\link\proj\..\x`, `E:\link\proj\a`} {
		if _, xerr := reviewPaths(mt, []string{bad}); xerr == nil || xerr.Code != CodeInvalid {
			t.Errorf("%q: %v", bad, xerr)
		}
	}
	// A source with no guest path must not match each absolute path.
	mt.Source = `\\server\share\proj`
	if got, xerr := reviewPaths(mt, []string{"/etc/passwd"}); xerr == nil {
		t.Errorf("a path outside the workspace: %q", got)
	}
}

func TestReviewMountRules(t *testing.T) {
	if xerr := checkReviewMounts([]backend.Mount{{Source: "/a", Destination: "/a", ReadOnly: true}}); xerr != nil {
		t.Fatal(xerr)
	}
	if xerr := checkReviewMounts([]backend.Mount{{Source: "/a", Destination: "/a", ReadOnly: true}, {Source: "/b", Destination: "/b"}}); xerr == nil || !strings.HasPrefix(xerr.Message, "mount 2:") {
		t.Fatalf("error %v", xerr)
	}
	sb := &Sandbox{Mode: ModeReview, Backend: "libkrun", Mounts: []backend.Mount{{Source: "/r", Destination: "/w", ReadOnly: true, Review: true}}}
	if c := reviewConfig(sb); c == nil || c.UserXattr || c.Path != "/w" {
		t.Fatalf("config %+v", c)
	}
	sb.Shadows = []string{"/w/node_modules", "/other"}
	sb.Mounts = append(sb.Mounts, backend.Mount{Source: "/d", Destination: "/w/data", ReadOnly: true}, backend.Mount{Source: "/e", Destination: "/e", ReadOnly: true})
	if got := reviewSkip(sb, sb.Mounts[0]); !slices.Equal(got, []string{"node_modules", "data"}) {
		t.Fatalf("skip %v", got)
	}
}

func TestReviewSplitGet(t *testing.T) {
	long := strings.Repeat(strings.Repeat("d", 200)+"/", 18)
	var paths []string
	for i := range 400 {
		paths = append(paths, fmt.Sprintf("%sf%03d", long, i))
	}
	groups := splitReviewGet(paths)
	if len(groups) < 2 {
		t.Fatalf("%d groups", len(groups))
	}
	if joined := slices.Concat(groups...); !slices.Equal(joined, paths) {
		t.Fatal("the groups do not keep the paths")
	}
	for i, g := range groups {
		b, _ := json.Marshal(guestproto.Request{Op: guestproto.OpReviewGet, Paths: g})
		if len(b) > guestproto.MaxFrame {
			t.Fatalf("group %d: a request of %d bytes", i, len(b))
		}
	}
	if g := splitReviewGet([]string{"a"}); len(g) != 1 || !slices.Equal(g[0], []string{"a"}) {
		t.Fatalf("groups %v", g)
	}

	// A fetch of a running sandbox sends one request for each group, and
	// gives one tar stream.
	te := newTestEnv(t)
	sb, _, u := reviewBox(te, "proj")
	for _, p := range paths {
		u.file(p, "body of "+p[len(p)-4:])
	}
	te.mi.mu.Lock()
	rt := te.mi.byID[sb.ID].rt
	te.mi.mu.Unlock()
	g := &guestReview{rt: rt, name: sb.Name}
	rc, err := g.Fetch(bg, paths)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(rc)
	for i := 0; ; i++ {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			if i != len(paths) {
				t.Fatalf("%d entries", i)
			}
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(tr)
		if h.Name != paths[i] || string(body) != "body of "+paths[i][len(paths[i])-4:] {
			t.Fatalf("entry %d: %q %q", i, h.Name, body)
		}
	}
	rc.Close()
	if n := len(te.drv.guest(sb.ID).ops(guestproto.OpReviewGet)); n != len(groups) {
		t.Fatalf("%d get requests, want %d", n, len(groups))
	}
}

func TestReviewJoinTars(t *testing.T) {
	u := newFakeUpper()
	u.file("a", "aa")
	u.file("b", "bb")
	u.put(guestproto.ReviewEntry{Path: "d", Type: guestproto.ReviewDirectory, Mode: 0o755}, nil)
	u.put(guestproto.ReviewEntry{Path: "l", Type: guestproto.ReviewSymlink, Link: "a"}, nil)
	get := func(_ context.Context, paths []string) (io.ReadCloser, error) {
		var b bytes.Buffer
		if err := u.writeTar(&b, paths); err != nil {
			return nil, err
		}
		return io.NopCloser(&b), nil
	}
	rc := joinTars(bg, [][]string{{"a", "d"}, {"l", "b"}}, get)
	var names []string
	tr := tar.NewReader(rc)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, h.Name)
		if h.Name == "l" && (h.Typeflag != tar.TypeSymlink || h.Linkname != "a") {
			t.Fatalf("link %+v", h)
		}
	}
	rc.Close()
	if !slices.Equal(names, []string{"a", "d/", "l", "b"}) {
		t.Fatalf("names %v", names)
	}

	// An error of a get, and a stream with more entries than paths.
	failing := func(ctx context.Context, paths []string) (io.ReadCloser, error) {
		if paths[0] == "b" {
			return nil, errors.New("the get failed")
		}
		return get(ctx, paths)
	}
	rc = joinTars(bg, [][]string{{"a"}, {"b"}}, failing)
	if _, err := io.ReadAll(rc); err == nil || !strings.Contains(err.Error(), "the get failed") {
		t.Fatalf("error %v", err)
	}
	rc.Close()
	extra := func(ctx context.Context, _ []string) (io.ReadCloser, error) { return get(ctx, []string{"a", "b"}) }
	rc = joinTars(bg, [][]string{{"a"}}, extra)
	if _, err := io.ReadAll(rc); err == nil || !strings.Contains(err.Error(), "more than 1 entries") {
		t.Fatalf("error %v", err)
	}
	rc.Close()

	// A close before the end stops the work.
	block := make(chan struct{})
	slow := func(ctx context.Context, _ []string) (io.ReadCloser, error) {
		<-ctx.Done()
		close(block)
		return nil, ctx.Err()
	}
	rc = joinTars(bg, [][]string{{"a"}}, slow)
	rc.Close()
	select {
	case <-block:
	case <-time.After(5 * time.Second):
		t.Fatal("the close did not stop the get")
	}
}

func TestReviewReadList(t *testing.T) {
	var b bytes.Buffer
	e := guestproto.ReviewEntry{Path: "a", Type: guestproto.ReviewFile, Mode: 0o644}
	guestproto.WriteReviewBatch(&b, []guestproto.ReviewEntry{e}, false, false)
	e.Path = "b"
	guestproto.WriteReviewBatch(&b, []guestproto.ReviewEntry{e}, true, true)
	got, truncated, cut, err := readReviewList(&b, maxReviewListBytes)
	if err != nil || !truncated || cut || len(got) != 2 {
		t.Fatalf("%v %v %v %+v", err, truncated, cut, got)
	}
	if _, _, _, err := readReviewList(bytes.NewReader(nil), maxReviewListBytes); err == nil {
		t.Fatal("an empty stream")
	}
	if _, _, _, err := readReviewList(strings.NewReader("\x00\x00\x00\x02{]"), maxReviewListBytes); err == nil {
		t.Fatal("a bad frame")
	}

	// The paths and the link targets have a byte limit: the list stops
	// before the entry that passes it, and is truncated. A guest cannot
	// make the daemon hold gigabytes of text.
	b.Reset()
	long := strings.Repeat("x", 200)
	for i := 0; i < 3; i++ {
		var batch []guestproto.ReviewEntry
		for j := 0; j < 10; j++ {
			batch = append(batch, guestproto.ReviewEntry{Path: fmt.Sprintf("d%d/l%d", i, j), Type: guestproto.ReviewSymlink, Mode: 0o777, Link: long})
		}
		guestproto.WriteReviewBatch(&b, batch, i == 2, false)
	}
	per := len("d0/l0") + len(long)
	got, truncated, cut, err = readReviewList(&b, 15*per)
	if err != nil || !truncated || !cut || len(got) != 15 {
		t.Fatalf("over the byte limit: %v %v %v %d entries, want 15", err, truncated, cut, len(got))
	}
	if maxReviewListBytes > 64<<20 {
		t.Errorf("the byte limit %d is too large", maxReviewListBytes)
	}

	// The driver list refuses data after the last batch.
	r := &readerReview{r: trailingReader{}, id: "x"}
	if _, _, err := r.list(bg); err == nil || !strings.Contains(err.Error(), "after its last batch") {
		t.Fatalf("error %v", err)
	}
	// The error of the driver tells why the list ended.
	r = &readerReview{r: failingReader{}, id: "x"}
	if _, _, err := r.list(bg); err == nil || !strings.Contains(err.Error(), "the driver failed") {
		t.Fatalf("error %v", err)
	}
}

// trailingReader writes a list with a batch after its last batch.
type trailingReader struct{}

func (trailingReader) ReviewList(_ context.Context, _ string, w io.Writer) error {
	for range 2 {
		if _, err := guestproto.WriteReviewBatch(w, nil, true, false); err != nil {
			return err
		}
	}
	return nil
}

func (trailingReader) ReviewGet(context.Context, string, []string, io.Writer) error {
	return errors.New("no get")
}

// bigReader writes a list whose paths pass maxReviewListBytes, and then
// more batches.
type bigReader struct{}

func (bigReader) ReviewList(ctx context.Context, _ string, w io.Writer) error {
	name := strings.Repeat("n", 250)
	dir := strings.TrimSuffix(strings.Repeat(name+"/", 15), "/")
	var batch []guestproto.ReviewEntry
	for i := 0; i*len(dir) < 2*maxReviewListBytes; i++ {
		batch = append(batch, guestproto.ReviewEntry{Path: fmt.Sprintf("%s/f%d", dir, i), Type: guestproto.ReviewFile, Mode: 0o644})
		if len(batch) == 200 {
			n, err := guestproto.WriteReviewBatch(w, batch, false, false)
			if err != nil {
				return err
			}
			batch = batch[n:]
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	_, err := guestproto.WriteReviewBatch(w, batch, true, false)
	return err
}

func (bigReader) ReviewGet(context.Context, string, []string, io.Writer) error {
	return errors.New("no get")
}

// TestReviewListByteLimit checks that the driver list stops at
// maxReviewListBytes: the list is truncated, and the rest of the stream
// is not an error.
func TestReviewListByteLimit(t *testing.T) {
	r := &readerReview{r: bigReader{}, id: "x"}
	entries, truncated, err := r.list(bg)
	if err != nil || !truncated {
		t.Fatalf("list: %v, truncated %v", err, truncated)
	}
	size := 0
	for _, e := range entries {
		size += len(e.Path) + len(e.Link)
	}
	if size > maxReviewListBytes || size < maxReviewListBytes-2*guestproto.MaxReviewPath {
		t.Errorf("the list has %d bytes of paths, want close to %d", size, maxReviewListBytes)
	}
}

// failingReader fails before the last batch.
type failingReader struct{}

func (failingReader) ReviewList(_ context.Context, _ string, w io.Writer) error {
	if _, err := guestproto.WriteReviewBatch(w, nil, false, false); err != nil {
		return err
	}
	return errors.New("the driver failed")
}

func (failingReader) ReviewGet(context.Context, string, []string, io.Writer) error {
	return errors.New("no get")
}

// A large patch streams after its first part.
func TestReviewLargePatch(t *testing.T) {
	te := newTestEnv(t)
	sb, _, u := reviewBox(te, "proj")
	line := strings.Repeat("x", 99) + "\n"
	for i := range 6 {
		u.file(fmt.Sprintf("big%d.txt", i), strings.Repeat(line, 9000))
	}
	rc, err := te.m.Patch(bg, sb.Name, PatchOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := rc.(*patchStream); !ok {
		t.Fatalf("a patch of 5 MiB is a %T", rc)
	}
	n, err := io.Copy(io.Discard, rc)
	rc.Close()
	if err != nil || n < patchBuffer {
		t.Fatalf("%d bytes: %v", n, err)
	}
	// A close before the end stops the patch.
	rc, err = te.m.Patch(bg, sb.Name, PatchOptions{})
	if err != nil {
		t.Fatal(err)
	}
	rc.Close()
}

// The review lock: a remove waits for a change of the review state.
func TestReviewRemoveWaitsForStateWrite(t *testing.T) {
	te := newTestEnv(t)
	sb, _, _ := reviewBox(te, "proj")
	te.mustOp(te.m.Stop(bg, sb.Name, 0))
	te.mi.mu.Lock()
	e := te.mi.byID[sb.ID]
	te.mi.mu.Unlock()
	if err := lockReview(bg, e); err != nil {
		t.Fatal(err)
	}
	op, err := te.m.Remove(bg, sb.Name, false)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if o, _ := te.m.Operation(op.ID); o.State == OpSucceeded {
		t.Fatal("the remove did not wait for the review lock")
	}
	unlockReview(e)
	if o := te.wait(op); o.State != OpSucceeded {
		t.Fatalf("remove %+v", o.Err)
	}
	// A change of the review state after the remove writes no file.
	te.mi.updateReview(e, nil, &review.State{Pending: 1})
	if _, err := os.Stat(te.paths.SandboxDataDir(sb.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("data folder: %v", err)
	}
}

// A diff waits only a short time for the review lock that an apply holds, and an
// old diff does not change the state after an apply.
func TestReviewObserveSkips(t *testing.T) {
	te := newTestEnv(t)
	sb, _, u := reviewBox(te, "proj")
	u.file("new.txt", "new\n")
	te.mi.mu.Lock()
	e := te.mi.byID[sb.ID]
	te.mi.mu.Unlock()
	if err := lockReview(bg, e); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := te.m.Diff(bg, sb.Name, DiffOptions{})
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the diff waits for the review lock")
	}
	unlockReview(e)
	if got := te.get(sb.Name).Review; !got.CheckedAt.IsZero() || got.Pending != 0 {
		t.Fatalf("a diff changed the state while the lock was held: %+v", got)
	}

	base := te.reviewRecords(sb.ID)
	if _, err := te.m.Apply(bg, sb.Name, review.ApplyRequest{Paths: []string{"new.txt"}}); err != nil {
		t.Fatal(err)
	}
	after := te.reviewRecords(sb.ID)
	if _, ok := after.Applied["new.txt"]; !ok {
		t.Fatalf("records %+v", after)
	}
	// The diff of an empty list would drop the record.
	r := &reviewRun{m: te.mi, e: e, base: base}
	if r.observeReview(bg, &review.Diff{}, true) {
		t.Error("an old diff tells that it stored its number")
	}
	if te.reviewRecords(sb.ID) != after {
		t.Fatal("an old diff changed the state after an apply")
	}
	r.base = after
	if !r.observeReview(bg, &review.Diff{}, true) {
		t.Error("a new diff did not store its number")
	}
	if st := te.reviewRecords(sb.ID); len(st.Applied) != 0 {
		t.Fatalf("records %+v", st)
	}
}

func FuzzReviewState(f *testing.F) {
	f.Add([]byte(`{"version":1,"state":{"applied":{"a.txt":{"type":"file","guest":"sha256:` + strings.Repeat("a", 64) + `"}},"pending":2}}`))
	f.Add([]byte(`{"version":1,"state":{"discarded":{"d/e":{"type":"symlink","link":"../x"}}}}`))
	f.Add([]byte(`{"version":1,"state":{}}`))
	f.Add([]byte(`{}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		st, err := parseReviewState(data)
		if err != nil {
			return
		}
		if st == nil || st.Pending < 0 {
			t.Fatalf("state %+v", st)
		}
		for _, it := range st.PruneList() {
			if err := guestproto.CheckReviewPrune(it); err != nil {
				t.Fatalf("prune item %+v: %v", it, err)
			}
		}
		b, err := json.Marshal(reviewStateData{Version: reviewStateVersion, State: st})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := parseReviewState(b); err != nil {
			t.Fatalf("round trip: %v", err)
		}
	})
}
