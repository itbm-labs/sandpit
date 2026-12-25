package sandbox

import (
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/fsevents"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/helperproto"
	"github.com/itbm-labs/sandpit/internal/waittest"
)

// countRefreshes makes the fake helper count the refreshes of the review
// overlay. answer makes the answer of each one; nil means OK.
func countRefreshes(fe *fsEnv, answer func(n int32) helperproto.ControlResponse) *atomic.Int32 {
	var n atomic.Int32
	fe.drv.mu.Lock()
	defer fe.drv.mu.Unlock()
	fe.drv.control = func(_ string, req helperproto.ControlRequest) helperproto.ControlResponse {
		if req.Op != helperproto.OpReviewRefresh {
			return helperproto.ControlResponse{OK: true}
		}
		i := n.Add(1)
		if answer != nil {
			return answer(i)
		}
		return helperproto.ControlResponse{OK: true}
	}
	return &n
}

// settled waits until the count n does not change for longer than the
// refresh that repeats the last one, and returns it.
func settled(n *atomic.Int32) int32 {
	for {
		v := n.Load()
		time.Sleep(fsRefreshAgain + 500*time.Millisecond)
		if n.Load() == v {
			return v
		}
	}
}

// TestReviewRefreshOnHost checks that the daemon asks the helper of a gVisor
// sandbox in review mode to refresh the overlay at the start of the watch
// and after a host change of a name, and that the guest agent gets no
// events.
func TestReviewRefreshOnHost(t *testing.T) {
	fe := newFSEnv(t)
	n := countRefreshes(fe, nil)
	ws := workspaceDir(t, "refresh")
	if err := os.WriteFile(filepath.Join(ws, "a.txt"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	fe.create(CreateRequest{Agent: "claude", Name: "refresh", Workspace: ws, Mode: ModeReview, Start: true})
	eventually(t, "the refresh at the start of the watch", func() bool { return n.Load() == 1 })

	// A replaced file: one or more batches, and then one repeat.
	tmp := filepath.Join(ws, ".tmp")
	if err := os.WriteFile(tmp, []byte("b"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, filepath.Join(ws, "a.txt")); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the refresh after a rename", func() bool { return n.Load() >= 2 })
	after := settled(n)
	if after < 3 {
		t.Errorf("%d refreshes, want also the repeated one", after)
	}
	// The repeat comes one time only.
	time.Sleep(fsRefreshAgain + 500*time.Millisecond)
	if got := n.Load(); got != after {
		t.Errorf("%d refreshes with no host change, want %d", got, after)
	}
	if err := os.Remove(filepath.Join(ws, "a.txt")); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the refresh after a removal", func() bool { return n.Load() > after })
	if c := fe.fs.calls.Load(); c != 0 {
		t.Errorf("%d file event calls to the guest agent, want 0", c)
	}
}

// TestReviewRefreshRepeatWithWrites checks that a host program that writes to
// a file all the time does not put off the repeated refresh.
func TestReviewRefreshRepeatWithWrites(t *testing.T) {
	fe := newFSEnv(t)
	var last atomic.Int64 // the time of the last refresh
	var n, repeats atomic.Int32
	countRefreshes(fe, func(int32) helperproto.ControlResponse {
		// The refreshes for the batches of one change come in a much
		// shorter time.
		now := time.Now().UnixNano()
		if d := time.Duration(now - last.Swap(now)); d >= fsRefreshAgain/2 {
			repeats.Add(1)
		}
		n.Add(1)
		return helperproto.ControlResponse{OK: true}
	})
	ws := workspaceDir(t, "writes")
	log, err := os.Create(filepath.Join(ws, "log"))
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	fe.create(CreateRequest{Agent: "claude", Name: "writes", Workspace: ws, Mode: ModeReview, Start: true})
	eventually(t, "the refresh at the start of the watch", func() bool { return n.Load() == 1 })
	if err := os.WriteFile(filepath.Join(ws, "new"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the refresh after a new file", func() bool { return n.Load() >= 2 })
	repeats.Store(0)
	write := func() {
		if _, err := log.WriteString("x"); err != nil {
			t.Fatal(err)
		}
		time.Sleep(fsevents.Window)
	}
	for start := time.Now(); repeats.Load() == 0; write() {
		if time.Since(start) > waittest.Limit {
			t.Fatal("no repeated refresh during the writes")
		}
	}
	// The repeat comes one time only.
	for end := time.Now().Add(fsRefreshAgain + 500*time.Millisecond); time.Now().Before(end); {
		write()
	}
	if got := repeats.Load(); got != 1 {
		t.Errorf("%d repeated refreshes during the writes, want 1", got)
	}
}

// TestReviewRefreshRefused checks that the daemon stops to ask a helper that
// cannot refresh the overlay, for example an older one.
func TestReviewRefreshRefused(t *testing.T) {
	fe := newFSEnv(t)
	n := countRefreshes(fe, func(int32) helperproto.ControlResponse {
		return helperproto.ControlResponse{Error: "unknown control operation"}
	})
	ws := workspaceDir(t, "refused")
	fe.create(CreateRequest{Agent: "claude", Name: "refused", Workspace: ws, Mode: ModeReview, Start: true})
	eventually(t, "the first refresh", func() bool { return n.Load() == 1 })
	for _, f := range []string{"a", "b"} {
		if err := os.WriteFile(filepath.Join(ws, f), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		time.Sleep(4 * fsevents.Window)
	}
	if got := n.Load(); got != 1 {
		t.Errorf("%d refreshes after a refusal, want 1", got)
	}
}

// TestHostReviewRoots checks which sandboxes have a review overlay that the
// helper refreshes, and the folders that the watch excludes.
func TestHostReviewRoots(t *testing.T) {
	ws, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ref := t.TempDir()
	sb := &Sandbox{
		Mode: ModeReview, Backend: backendGVisor,
		Mounts: []backend.Mount{
			{Source: ws, Destination: "/w", ReadOnly: true, Review: true},
			{Source: ref, Destination: "/w/ref", ReadOnly: true},
		},
		Shadows: []string{"/w/node_modules"},
	}
	got := hostReviewRoots(sb)
	if len(got) != 1 || got[0].Path != ws || !slices.Equal(got[0].Exclude, []string{"node_modules", "ref"}) {
		t.Errorf("the roots: %+v", got)
	}
	for _, b := range []string{backendLibkrun, backendVZ, backendOpenVMM, "plugin"} {
		sb.Backend = b
		if got := hostReviewRoots(sb); got != nil {
			t.Errorf("the roots on %s: %+v", b, got)
		}
	}
	sb.Backend, sb.Mode = backendGVisor, ModeDirect
	if got := hostReviewRoots(sb); got != nil {
		t.Errorf("the roots in direct mode: %+v", got)
	}
}

func TestChangesNames(t *testing.T) {
	for kind, want := range map[string]bool{
		guestproto.FSCreate: true, guestproto.FSRename: true, guestproto.FSRemove: true, guestproto.FSOverflow: true,
		guestproto.FSWrite: false, guestproto.FSAttrib: false,
	} {
		if got := changesNames([]guestproto.FSEvent{{Kind: guestproto.FSWrite, Path: "a"}, {Kind: kind, Path: "b"}}); got != want {
			t.Errorf("changesNames(%s) = %v, want %v", kind, got, want)
		}
	}
}
