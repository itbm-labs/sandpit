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
	"strconv"
	"strings"

	"github.com/itbm/sandpit/internal/paths"
)

// errLocked is returned by lockFile when another process holds the lock.
var errLocked = errors.New("the file is locked by another process")

// instance is the claim of this daemon on its runtime folder: the locked
// PID file and the socket.
type instance struct {
	paths paths.Paths
	log   *slog.Logger
	pid   *os.File
	// socketMade is true after this daemon made the socket.
	socketMade bool
}

// acquireInstance refuses to start when another daemon owns the socket. It
// locks and writes the PID file, and removes a stale socket.
func acquireInstance(p paths.Paths, log *slog.Logger) (*instance, error) {
	sock, pidPath := p.Socket(), p.PIDFile()
	f, err := os.OpenFile(pidPath, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open the PID file: %w", err)
	}
	if err := lockFile(f); err != nil {
		pid := readPID(f)
		f.Close()
		if errors.Is(err, errLocked) {
			return nil, anotherDaemon(pid, sock)
		}
		return nil, fmt.Errorf("lock the PID file %s: %w", pidPath, err)
	}
	ok, removePID := false, false
	defer func() {
		if !ok {
			if removePID {
				_ = os.Remove(pidPath)
			}
			f.Close()
		}
	}()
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
	if fi, err := os.Lstat(sock); err == nil {
		if fi.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("%s exists and is not a socket; remove it", sock)
		}
		if old := readPID(f); old > 0 && old != os.Getpid() && processAlive(old) {
			log.Warn("the process of the PID file runs, but it does not answer on the socket", "pid", old)
		}
		if err := os.Remove(sock); err != nil {
			return nil, fmt.Errorf("remove the stale socket %s: %w", sock, err)
		}
		log.Info("removed a stale socket", "socket", sock)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("check the socket %s: %w", sock, err)
	}
	if err := f.Truncate(0); err != nil {
		return nil, fmt.Errorf("write the PID file: %w", err)
	}
	if _, err := f.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 0); err != nil {
		return nil, fmt.Errorf("write the PID file: %w", err)
	}
	_ = f.Sync()
	ok = true
	return &instance{paths: p, log: log, pid: f}, nil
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
		if err := os.Remove(i.paths.Socket()); err != nil && !errors.Is(err, os.ErrNotExist) {
			i.log.Warn("remove the socket", "error", err)
		}
	}
	// Remove the file while the lock is held, so that a new daemon that
	// opens it after this point makes a new file.
	if err := os.Remove(i.paths.PIDFile()); err != nil && !errors.Is(err, os.ErrNotExist) {
		i.log.Warn("remove the PID file", "error", err)
	}
	_ = i.pid.Close()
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

// healthy tells if a daemon answers GET /v1/system/health on sock.
func healthy(sock string) bool {
	if _, err := os.Lstat(sock); err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), healthTimeout)
	defer cancel()
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", sock)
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
