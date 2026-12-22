package fsevents

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"

	"golang.org/x/sys/windows"
)

// notifyMask are the changes that a folder handle reports: names of files
// and folders (create, remove, rename), the last write time, the size and
// the attributes.
const notifyMask = windows.FILE_NOTIFY_CHANGE_FILE_NAME | windows.FILE_NOTIFY_CHANGE_DIR_NAME |
	windows.FILE_NOTIFY_CHANGE_LAST_WRITE | windows.FILE_NOTIFY_CHANGE_SIZE |
	windows.FILE_NOTIFY_CHANGE_ATTRIBUTES

// New returns the Source of this host. On Windows, each root of a Watch
// has its own folder handle, and ReadDirectoryChangesW reports the changes
// of the root and of all folders under it. Thus the watch cap does not
// apply, and Limited stays false. Watches gives the number of roots that
// have a handle.
func New() (Source, error) {
	return &winSource{watches: map[*winWatch]struct{}{}}, nil
}

// winSource is the Windows Source.
type winSource struct {
	mu      sync.Mutex
	closed  bool
	watches map[*winWatch]struct{}
}

// winWatch is the Source data of one Watch.
type winWatch struct {
	sw   *streamWatch
	dirs []*winDir
	wg   sync.WaitGroup
	once sync.Once
}

// winDir is the folder handle of one root, with its read buffer. The
// kernel writes to buf and ov until the read ends, so they stay in this
// heap object until the goroutine of the root returns.
type winDir struct {
	root uint16
	h    windows.Handle
	// io is the event of the read. stop is set to stop the goroutine.
	io, stop windows.Handle
	ov       windows.Overlapped
	buf      []byte
}

// Watch opens a folder handle for each root and starts to read its
// changes. See Source.
func (s *winSource) Watch(opts Options) (*Watch, error) {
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
	sr, err := openStreamRoots(roots, nil)
	if err != nil {
		return nil, err
	}
	ww := &winWatch{}
	w := newWatch(len(roots), opts.OnLimit, func() { s.stop(ww) })
	ww.sw = &streamWatch{w: w, roots: sr}
	for i := range sr {
		d, err := openWinDir(uint16(i), &sr[i])
		if err != nil {
			ww.closeDirs()
			closeStreamRoots(sr)
			return nil, fmt.Errorf("file events: root %d: %w", i, err)
		}
		ww.dirs = append(ww.dirs, d)
	}
	w.watches.Store(int64(len(ww.dirs)))
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		ww.closeDirs()
		closeStreamRoots(sr)
		return nil, ErrClosed
	}
	s.watches[ww] = struct{}{}
	// Start the goroutines before Close can see the Watch, so that its
	// stop waits for them.
	for _, d := range ww.dirs {
		ww.wg.Add(1)
		go func() {
			defer ww.wg.Done()
			ww.read(d)
		}()
	}
	s.mu.Unlock()
	return w, nil
}

// openWinDir opens the folder handle of a root. The handle must name the
// folder of the open os.Root: a link that took the place of the folder
// between the two opens gives an error.
func openWinDir(i uint16, r *streamRoot) (*winDir, error) {
	p, err := windows.UTF16PtrFromString(longPath(r.prefixes[0]))
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(p, windows.FILE_LIST_DIRECTORY|windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OVERLAPPED, 0)
	if err != nil {
		return nil, fmt.Errorf("open the folder: %w", err)
	}
	d := &winDir{root: i, h: h, buf: make([]byte, notifyBufSize)}
	fail := func(err error) (*winDir, error) {
		d.close()
		return nil, err
	}
	if err := sameRootFolder(r.open, h); err != nil {
		return fail(err)
	}
	if d.io, err = windows.CreateEvent(nil, 1, 0, nil); err != nil {
		return fail(err)
	}
	d.ov.HEvent = d.io
	if d.stop, err = windows.CreateEvent(nil, 1, 0, nil); err != nil {
		return fail(err)
	}
	return d, nil
}

// sameRootFolder checks that the handle h names the folder of the root.
func sameRootFolder(root *os.Root, h windows.Handle) error {
	f, err := root.Open(".")
	if err != nil {
		return err
	}
	defer f.Close()
	var a, b windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &a); err != nil {
		return err
	}
	if err := windows.GetFileInformationByHandle(h, &b); err != nil {
		return err
	}
	if a.VolumeSerialNumber != b.VolumeSerialNumber || a.FileIndexHigh != b.FileIndexHigh || a.FileIndexLow != b.FileIndexLow {
		return errors.New("the folder changed while it was opened")
	}
	if b.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return errors.New("not a folder")
	}
	return nil
}

// close closes the handles of the folder. The read must have ended.
func (d *winDir) close() {
	for _, h := range []windows.Handle{d.h, d.io, d.stop} {
		if h != 0 {
			windows.CloseHandle(h)
		}
	}
	d.h, d.io, d.stop = 0, 0, 0
}

// read reads the changes of one root until stop is set or the folder
// handle fails. A full buffer (the kernel lost changes) gives an
// FSOverflow event, and so does a folder handle that fails, for example
// because the root folder is gone. The Watch then has no events for this
// root.
func (ww *winWatch) read(d *winDir) {
	w := ww.sw.w
	lost := func() {
		w.addOverflow()
		w.watches.Add(-1)
	}
	for {
		windows.ResetEvent(d.io)
		err := windows.ReadDirectoryChanges(d.h, &d.buf[0], uint32(len(d.buf)), true, notifyMask, nil, &d.ov, 0)
		if err != nil && !errors.Is(err, windows.ERROR_IO_PENDING) {
			lost()
			return
		}
		ev, err := windows.WaitForMultipleObjects([]windows.Handle{d.io, d.stop}, false, windows.INFINITE)
		if err != nil || ev != windows.WAIT_OBJECT_0 {
			// Stop: cancel the read, and wait for its end, because the
			// kernel can still write to buf and ov.
			windows.CancelIoEx(d.h, &d.ov)
			var n uint32
			windows.GetOverlappedResult(d.h, &d.ov, &n, true)
			return
		}
		var n uint32
		err = windows.GetOverlappedResult(d.h, &d.ov, &n, false)
		switch {
		case errors.Is(err, windows.ERROR_NOTIFY_ENUM_DIR), err == nil && n == 0:
			// The changes did not fit in the buffer.
			w.addOverflow()
		case err != nil:
			lost()
			return
		default:
			if perr := parseNotify(d.buf[:min(int(n), len(d.buf))], func(action uint32, name string) {
				ww.sw.handleNotify(d.root, action, name)
			}); perr != nil {
				w.addOverflow()
			}
		}
	}
}

// stop stops the goroutines of the roots, and then closes the handles and
// the roots. A second call waits for the first.
func (ww *winWatch) stop() {
	ww.once.Do(func() {
		for _, d := range ww.dirs {
			windows.SetEvent(d.stop)
		}
		ww.wg.Wait()
		ww.closeDirs()
		closeStreamRoots(ww.sw.roots)
	})
}

// closeDirs closes the handles of the roots. No goroutine may read them.
func (ww *winWatch) closeDirs() {
	for _, d := range ww.dirs {
		d.close()
	}
}

// stop removes a Watch. Watch.Close calls it.
func (s *winSource) stop(ww *winWatch) {
	s.mu.Lock()
	delete(s.watches, ww)
	s.mu.Unlock()
	ww.stop()
}

// Close stops all watches. Next of each Watch then returns ErrClosed.
func (s *winSource) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	wws := make([]*winWatch, 0, len(s.watches))
	for ww := range s.watches {
		wws = append(wws, ww)
	}
	clear(s.watches)
	s.mu.Unlock()
	for _, ww := range wws {
		ww.stop()
		ww.sw.w.watches.Store(0)
		ww.sw.w.fail(ErrClosed)
	}
	return nil
}

// openStreamDir opens the folder dir of the root for reportTree. A link
// or a junction in the place of the folder gives an error, so reportTree
// does not go into it. The open folder must be the one that Lstat saw.
func openStreamDir(r *os.Root, dir string) (*os.File, error) {
	li, err := r.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !li.IsDir() {
		return nil, fmt.Errorf("%s is not a folder", dir)
	}
	f, err := r.Open(dir)
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err != nil || !fi.IsDir() || !os.SameFile(li, fi) {
		f.Close()
		return nil, fmt.Errorf("%s changed while it was opened", dir)
	}
	return f, nil
}

// longPath returns the form of the absolute path p that has no length
// limit: \\?\C:\... for a drive path, and \\?\UNC\server\share\... for a
// network path. A path that has the form already does not change.
func longPath(p string) string {
	switch {
	case strings.HasPrefix(p, `\\?\`), strings.HasPrefix(p, `\\.\`):
		return p
	case strings.HasPrefix(p, `\\`):
		return `\\?\UNC\` + p[2:]
	case len(p) >= 3 && p[1] == ':' && p[2] == '\\':
		return `\\?\` + p
	}
	return p
}
