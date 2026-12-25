package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/itbm-labs/sandpit/internal/diskspace"
	"github.com/itbm-labs/sandpit/internal/paths"
)

// errLocked is returned by lockFile when another process holds the lock.
var errLocked = errors.New("the file is locked by another process")

// maxLockTries is the number of times that lockPIDFile opens the PID file
// again when a stopping daemon removed it.
const maxLockTries = 10

// testAfterPIDOpen runs in lockPIDFile after the open, in tests.
var testAfterPIDOpen func()

// instance is the claim of this daemon on its folders: the locked PID file
// and the socket in the runtime folder, and the locked lock files in the
// config, data and state folders.
type instance struct {
	paths paths.Paths
	log   *slog.Logger
	pid   *os.File
	// folders are the locked lock files of the other folders.
	folders []*os.File
	// socketMade is true after this daemon made the socket.
	socketMade bool
}

// acquireInstance refuses to start when another daemon owns the socket, or
// when another daemon uses the config, data or state folder (for example a
// daemon that a shell with another XDG_RUNTIME_DIR started). It locks and
// writes the PID file and the lock files, and removes a stale socket.
func acquireInstance(p paths.Paths, log *slog.Logger) (*instance, error) {
	sock, pidPath := p.Socket(), p.PIDFile()
	f, err := lockPIDFile(pidPath, sock)
	if err != nil {
		return nil, err
	}
	ok, removePID := false, false
	var folders []*os.File
	defer func() {
		if !ok {
			for _, lf := range folders {
				_ = lf.Truncate(0)
				lf.Close()
			}
			if removePID {
				_ = os.Remove(pidPath)
			}
			f.Close()
		}
	}()
	// One daemon for each user: two daemons on the same sandboxes, policy
	// and secrets would undo the work of each other.
	folders, err = lockFolders(p, log)
	if err != nil {
		// Leave no empty PID file, which "sandpit daemon stop" would read.
		removePID = readPID(f) == 0
		return nil, err
	}
	// The lock is ours. A daemon that answers on the socket still owns it,
	// for example a daemon that does not lock the PID file.
	if healthy(sock) {
		pid := readPID(f)
		if pid == os.Getpid() {
			pid = 0
		}
		return nil, anotherDaemon(pid, sock)
	}
	removePID = true
	// A Unix socket file stays after a crash. A named pipe on Windows
	// goes away with the last handle to it.
	if err := removeStaleSocket(sock, readPID(f), log); err != nil {
		return nil, err
	}
	if err := f.Truncate(0); err != nil {
		return nil, fmt.Errorf("write the PID file: %w", err)
	}
	if _, err := f.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 0); err != nil {
		if !diskspace.IsFull(err) {
			return nil, fmt.Errorf("write the PID file: %w", err)
		}
		// The lock holds with no PID in the file, and a stop uses the API.
		log.Warn("the disk is full, so the PID file has no process ID", "file", pidPath, "error", err)
	}
	_ = f.Sync()
	ok = true
	return &instance{paths: p, log: log, pid: f, folders: folders}, nil
}

// lockPIDFile opens and locks the PID file. A daemon that stops removes the
// file while it holds the lock. A lock on a file that this process opened
// before that removal is a lock on a removed file, which a new daemon does
// not see: lockPIDFile then opens the path again. So two daemons never both
// hold the lock of the path.
func lockPIDFile(pidPath, sock string) (*os.File, error) {
	for try := 1; ; try++ {
		f, err := openPIDFile(pidPath)
		if err != nil {
			return nil, fmt.Errorf("open the PID file: %w", err)
		}
		if testAfterPIDOpen != nil {
			testAfterPIDOpen()
		}
		if err := lockFile(f); err != nil {
			pid := readPID(f)
			f.Close()
			if errors.Is(err, errLocked) {
				return nil, anotherDaemon(pid, sock)
			}
			return nil, fmt.Errorf("lock the PID file %s: %w", pidPath, err)
		}
		if isFileAt(f, pidPath) {
			return f, nil
		}
		f.Close()
		if try >= maxLockTries {
			return nil, fmt.Errorf("lock the PID file %s: another process removes the file again and again", pidPath)
		}
	}
}

// isFileAt tells if the open file f is the file at path now.
func isFileAt(f *os.File, path string) bool {
	a, err := f.Stat()
	if err != nil {
		return false
	}
	b, err := os.Stat(path)
	return err == nil && os.SameFile(a, b)
}

// folderLock is the content of a lock file in the config, data or state
// folder.
type folderLock struct {
	PID    int    `json:"pid"`
	Socket string `json:"socket"`
	// RuntimeDir is the runtime folder of the daemon. On Windows, the
	// socket is a named pipe, which is not in the runtime folder.
	RuntimeDir string `json:"runtime_dir,omitempty"`
}

// lockFolders locks the lock files of the config, data and state folders,
// and writes the PID and the socket of this daemon to them. The files stay
// after a stop: a removal while the lock is held would let two daemons hold
// a lock. A file system that has no locks (for example NFS with no lock
// service) gives a warning, and the daemon starts with no lock there.
func lockFolders(p paths.Paths, log *slog.Logger) (_ []*os.File, err error) {
	var held []*os.File
	defer func() {
		if err != nil {
			for _, f := range held {
				f.Close()
			}
		}
	}()
	content, err := json.Marshal(folderLock{PID: os.Getpid(), Socket: p.Socket(), RuntimeDir: p.RuntimeDir})
	if err != nil {
		return nil, err
	}
	content = append(content, '\n')
	for _, path := range p.LockFiles() {
		f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
		if err != nil {
			return nil, fmt.Errorf("open the lock file: %w", err)
		}
		// Two folders can be one folder by two paths, for example by a
		// symbolic link. A second lock of the same file would fail.
		if heldAlready(held, f) {
			f.Close()
			continue
		}
		if err := lockFile(f); err != nil {
			if errors.Is(err, errLocked) {
				other := readFolderLock(f)
				f.Close()
				return nil, folderInUse(filepath.Dir(path), folderName(p, path), other)
			}
			f.Close()
			log.Warn("cannot lock the lock file; this daemon does not keep a second daemon from using the folder", "file", path, "error", err)
			continue
		}
		held = append(held, f)
		if err := f.Truncate(0); err == nil {
			_, _ = f.WriteAt(content, 0)
		}
	}
	return held, nil
}

// heldAlready tells if f is a file of held.
func heldAlready(held []*os.File, f *os.File) bool {
	b, err := f.Stat()
	if err != nil {
		return false
	}
	for _, h := range held {
		if a, err := h.Stat(); err == nil && os.SameFile(a, b) {
			return true
		}
	}
	return false
}

// folderName names the folder of a lock file for a message.
func folderName(p paths.Paths, lockPath string) string {
	dir := filepath.Dir(lockPath)
	switch dir {
	case filepath.Clean(p.DataDir):
		return "data"
	case filepath.Clean(p.ConfigDir):
		return "config"
	}
	return "state"
}

// readFolderLock reads the lock file of another daemon.
func readFolderLock(f *os.File) folderLock {
	var l folderLock
	b := make([]byte, 4096)
	n, err := f.ReadAt(b, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return l
	}
	_ = json.Unmarshal(b[:n], &l)
	return l
}

// folderInUse is the error for a folder that another daemon uses.
func folderInUse(dir, name string, other folderLock) error {
	who := "another sandpitd"
	if other.PID > 0 {
		who = fmt.Sprintf("another sandpitd (PID %d)", other.PID)
	}
	if other.Socket == "" {
		return fmt.Errorf("%s uses the %s folder %s; run one daemon for each user: stop it first (sandpit daemon stop)", who, name, dir)
	}
	// An older daemon wrote no runtime folder. Its socket is in it.
	run := other.RuntimeDir
	if run == "" {
		run = filepath.Dir(other.Socket)
	}
	return fmt.Errorf("%s uses the %s folder %s, with the socket %s; run one daemon for each user: use that daemon (set SANDPIT_RUNTIME_DIR=%s, or the XDG_RUNTIME_DIR of its session), or stop it first",
		who, name, dir, other.Socket, run)
}

func anotherDaemon(pid int, sock string) error {
	if pid > 0 {
		return fmt.Errorf("another sandpitd (PID %d) owns the socket %s; stop it first (sandpit daemon stop)", pid, sock)
	}
	return fmt.Errorf("another sandpitd owns the socket %s; stop it first (sandpit daemon stop)", sock)
}

// release removes the socket and the PID file, and drops the lock.
func (i *instance) release() {
	if i.socketMade {
		if err := removeSocket(i.paths.Socket()); err != nil && !errors.Is(err, os.ErrNotExist) {
			i.log.Warn("remove the socket", "error", err)
		}
	}
	// Remove the file while the lock is held, so that a new daemon that
	// opens it after this point makes a new file. A new daemon that opened
	// it before sees the removal (lockPIDFile).
	if err := os.Remove(i.paths.PIDFile()); err != nil && !errors.Is(err, os.ErrNotExist) {
		i.log.Warn("remove the PID file", "error", err)
	}
	_ = i.pid.Close()
	// The lock files stay. Empty them, so that they name no daemon.
	for _, f := range i.folders {
		_ = f.Truncate(0)
		_ = f.Close()
	}
}

// readPID reads the process ID in the PID file. It returns 0 if there is
// none.
func readPID(f *os.File) int {
	b := make([]byte, 32)
	n, err := f.ReadAt(b, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b[:n])))
	if err != nil || pid <= 0 {
		return 0
	}
	return pid
}

// healthy tells if a daemon answers GET /v1/system/health on sock: a Unix
// socket, or a named pipe on Windows.
func healthy(sock string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), healthTimeout)
	defer cancel()
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialAPI(ctx, sock)
		},
		DisableKeepAlives: true,
	}
	defer tr.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://sandpitd/v1/system/health", nil)
	if err != nil {
		return false
	}
	resp, err := (&http.Client{Transport: tr}).Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	var h struct {
		Status string `json:"status"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&h) != nil {
		return false
	}
	return h.Status == "ok"
}
