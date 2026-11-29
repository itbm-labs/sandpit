//go:build darwin && cgo

package fsevents

/*
#cgo LDFLAGS: -framework CoreServices -framework CoreFoundation
#include <CoreServices/CoreServices.h>
#include <dispatch/dispatch.h>
#include <fcntl.h>
#include <stdint.h>
#include <stdlib.h>
#include <string.h>
#include <sys/param.h>

// sandpitFSEvents is the Go callback (fsevents_export_darwin.go).
extern void sandpitFSEvents(uintptr_t handle, size_t n, char **paths, uint32_t *flags);

static void sandpit_fsevents_cb(ConstFSEventStreamRef stream, void *info, size_t n, void *paths,
		const FSEventStreamEventFlags flags[], const FSEventStreamEventId ids[]) {
	(void)stream;
	(void)ids;
	sandpitFSEvents((uintptr_t)info, n, (char **)paths, (uint32_t *)flags);
}

typedef struct {
	FSEventStreamRef stream;
	dispatch_queue_t queue;
} sandpit_stream;

// sandpit_fsevents_start makes a stream for the paths and starts it on a
// new serial queue. It returns 0, -1 when the stream cannot be made, or
// -2 when the stream cannot start.
static int sandpit_fsevents_start(char **paths, int n, uintptr_t handle, double latency, uint32_t flags,
		sandpit_stream *out) {
	CFMutableArrayRef arr = CFArrayCreateMutable(kCFAllocatorDefault, n, &kCFTypeArrayCallBacks);
	if (arr == NULL) {
		return -1;
	}
	for (int i = 0; i < n; i++) {
		CFStringRef s = CFStringCreateWithFileSystemRepresentation(kCFAllocatorDefault, paths[i]);
		if (s == NULL) {
			CFRelease(arr);
			return -1;
		}
		CFArrayAppendValue(arr, s);
		CFRelease(s);
	}
	FSEventStreamContext ctx = {0, (void *)handle, NULL, NULL, NULL};
	FSEventStreamRef st = FSEventStreamCreate(kCFAllocatorDefault, sandpit_fsevents_cb, &ctx, arr,
		kFSEventStreamEventIdSinceNow, latency, flags);
	CFRelease(arr);
	if (st == NULL) {
		return -1;
	}
	dispatch_queue_t q = dispatch_queue_create("sandpit.fsevents", DISPATCH_QUEUE_SERIAL);
	if (q == NULL) {
		FSEventStreamRelease(st);
		return -1;
	}
	FSEventStreamSetDispatchQueue(st, q);
	if (!FSEventStreamStart(st)) {
		FSEventStreamInvalidate(st);
		FSEventStreamRelease(st);
		dispatch_release(q);
		return -2;
	}
	out->stream = st;
	out->queue = q;
	return 0;
}

static void sandpit_fsevents_noop(void *ctx) { (void)ctx; }

// sandpit_fsevents_stop stops and releases the stream. The empty task on
// the serial queue waits for a callback that runs. When the function
// returns, no callback runs, and none comes.
static void sandpit_fsevents_stop(sandpit_stream *s) {
	FSEventStreamStop(s->stream);
	FSEventStreamInvalidate(s->stream);
	FSEventStreamRelease(s->stream);
	dispatch_sync_f(s->queue, NULL, sandpit_fsevents_noop);
	dispatch_release(s->queue);
}

static int sandpit_getpath(int fd, char *buf) { return fcntl(fd, F_GETPATH, buf); }
*/
import "C"

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"runtime"
	"runtime/cgo"
	"sync"
	"time"
	"unsafe"
)

// The flags of FSEventStreamCreate.
const (
	fseCreateNoDefer    = 0x02
	fseCreateWatchRoot  = 0x04
	fseCreateFileEvents = 0x10
)

// streamFlags give the events of each item (FileEvents), the first event
// after a quiet time at once (NoDefer), and an event when the path of a
// root changes (WatchRoot).
const streamFlags = fseCreateFileEvents | fseCreateNoDefer | fseCreateWatchRoot

// streamLatency is the time that the stream collects events before it
// calls the callback. Watch collects for Window too.
const streamLatency = 25 * time.Millisecond

// New returns the Source of this host. On macOS, each Watch has its own
// FSEvents stream. The stream watches the roots and all folders under
// them, so the watch cap does not apply, and Limited stays false. Watches
// gives the number of roots.
func New() (Source, error) {
	return &streamSource{streams: map[*stream]struct{}{}}, nil
}

// streamSource is the macOS Source.
type streamSource struct {
	mu      sync.Mutex
	closed  bool
	streams map[*stream]struct{}
}

// stream is the FSEvents stream of one Watch.
type stream struct {
	sw   *streamWatch
	h    cgo.Handle
	cs   C.sandpit_stream
	once sync.Once
}

// Watch starts a stream for the roots. See Source.
func (s *streamSource) Watch(opts Options) (*Watch, error) {
	roots, _, err := checkOptions(opts, 0)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return nil, ErrClosed
	}
	sr, err := openStreamRoots(roots, kernelPath)
	if err != nil {
		return nil, err
	}
	st := &stream{}
	w := newWatch(len(roots), opts.OnLimit, func() { s.stop(st) })
	w.watches.Store(int64(len(roots)))
	st.sw = &streamWatch{w: w, roots: sr}
	st.h = cgo.NewHandle(st)
	if err := st.start(streamPaths(sr)); err != nil {
		st.h.Delete()
		closeStreamRoots(sr)
		return nil, err
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		st.stop()
		return nil, ErrClosed
	}
	s.streams[st] = struct{}{}
	s.mu.Unlock()
	return w, nil
}

// start makes and starts the C stream.
func (st *stream) start(paths []string) error {
	cps := make([]*C.char, len(paths))
	for i, p := range paths {
		cps[i] = C.CString(p)
	}
	defer func() {
		for _, c := range cps {
			C.free(unsafe.Pointer(c))
		}
	}()
	switch rc := C.sandpit_fsevents_start(&cps[0], C.int(len(cps)), C.uintptr_t(st.h), C.double(streamLatency.Seconds()), C.uint32_t(streamFlags), &st.cs); rc {
	case 0:
		return nil
	case -2:
		return errors.New("file events: the FSEvents stream does not start")
	default:
		return errors.New("file events: cannot make an FSEvents stream")
	}
}

// stop stops the stream, and then closes the roots. A second call waits
// for the first.
func (st *stream) stop() {
	st.once.Do(func() {
		C.sandpit_fsevents_stop(&st.cs)
		st.h.Delete()
		closeStreamRoots(st.sw.roots)
	})
}

// stop removes the stream of a Watch. Watch.Close calls it.
func (s *streamSource) stop(st *stream) {
	s.mu.Lock()
	delete(s.streams, st)
	s.mu.Unlock()
	st.stop()
}

// Close stops all streams. Next of each Watch then returns ErrClosed.
func (s *streamSource) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	sts := make([]*stream, 0, len(s.streams))
	for st := range s.streams {
		sts = append(sts, st)
	}
	clear(s.streams)
	s.mu.Unlock()
	for _, st := range sts {
		st.stop()
		st.sw.w.watches.Store(0)
		st.sw.w.fail(ErrClosed)
	}
	return nil
}

// deliver handles the events of one callback. It runs on the queue of
// the stream.
func (st *stream) deliver(n int, paths **C.char, flags *C.uint32_t) {
	if n <= 0 || paths == nil || flags == nil {
		return
	}
	ps := unsafe.Slice(paths, n)
	fs := unsafe.Slice(flags, n)
	for i := range ps {
		if ps[i] == nil {
			continue
		}
		l := C.strnlen(ps[i], C.size_t(maxStreamPath))
		if int(l) >= maxStreamPath {
			st.sw.w.addOverflow()
			continue
		}
		st.sw.handle(C.GoStringN(ps[i], C.int(l)), uint32(fs[i]))
	}
}

// kernelPath returns the path of the open file f, as the kernel gives it
// (F_GETPATH). The stream gives the paths of its events in this form: for
// example, /private/tmp for /tmp, and the case of the names on disk.
func kernelPath(f *os.File) (string, error) {
	buf := make([]byte, C.MAXPATHLEN)
	rc, err := C.sandpit_getpath(C.int(f.Fd()), (*C.char)(unsafe.Pointer(&buf[0])))
	runtime.KeepAlive(f)
	if rc < 0 {
		return "", fmt.Errorf("get the path of %s: %w", f.Name(), err)
	}
	if i := bytes.IndexByte(buf, 0); i >= 0 {
		buf = buf[:i]
	}
	return string(buf), nil
}
