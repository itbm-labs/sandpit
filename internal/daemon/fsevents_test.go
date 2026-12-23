package daemon

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/itbm-labs/sandpit/internal/fsevents"
	"github.com/itbm-labs/sandpit/internal/sandbox"
)

// countSource is an fsevents.Source that counts the calls of Close.
type countSource struct{ closed atomic.Int32 }

func (s *countSource) Watch(fsevents.Options) (*fsevents.Watch, error) {
	return nil, errors.New("not used")
}

func (s *countSource) Close() error {
	s.closed.Add(1)
	return nil
}

// TestFileEventSource checks that the daemon gives one file event Source
// to the sandbox manager and closes it when it stops, and that the daemon
// runs with no Source when the host has no file watcher.
func TestFileEventSource(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"source", nil},
		{"unsupported", fsevents.ErrUnsupported},
		{"failure", errors.New("too many inotify instances")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			useFileSecrets(t)
			p := testPaths(t)
			src := &countSource{}
			var made atomic.Int32
			var got fsevents.Source
			oldNew, oldMgr := newFSEvents, newManager
			newFSEvents = func() (fsevents.Source, error) {
				made.Add(1)
				if tc.err != nil {
					return nil, tc.err
				}
				return src, nil
			}
			newManager = func(ctx context.Context, o sandbox.Options) (*sandbox.Manager, error) {
				got = o.FileEvents
				if src.closed.Load() != 0 {
					t.Error("the Source is closed before the manager starts")
				}
				return oldMgr(ctx, o)
			}
			t.Cleanup(func() { newFSEvents, newManager = oldNew, oldMgr })
			stop := startDaemon(t, p)
			if err := stop(); err != nil {
				t.Fatal(err)
			}
			if n := made.Load(); n != 1 {
				t.Errorf("%d Sources for the daemon, want 1", n)
			}
			if tc.err != nil {
				if got != nil {
					t.Errorf("the manager got the Source %v after an error of New", got)
				}
				return
			}
			if got != fsevents.Source(src) {
				t.Errorf("the manager got the Source %v, want the Source of the daemon", got)
			}
			if n := src.closed.Load(); n != 1 {
				t.Errorf("the Source closed %d times at the stop of the daemon, want 1", n)
			}
		})
	}
}
