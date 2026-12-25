package cli

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/diskspace"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// daemonStartError is the error of a daemon process that ended at its
// start. err is the error of the process, and logSize is the size of the log
// file before the start.
func (a *app) daemonStartError(err error, logPath string, logSize int64) error {
	msg, hint := "sandpitd stopped at start", "Look at the log: sandpit daemon logs --tail 20 ("+logPath+")"
	if reason := lastDaemonError(logPath, logSize); reason != "" {
		return &sandpitError{msg: msg + ": " + reason, hint: hint}
	}
	if err != nil {
		msg += ": " + err.Error()
	}
	// With a full disk, the log does not have the reason.
	dir := filepath.Dir(logPath)
	if a.probes.diskFree != nil {
		if free, ferr := a.freeSpace(dir); ferr == nil && free < diskspace.SmallFullBytes {
			msg += ": " + diskspace.Message
			hint = "Free some disk space in the file system of " + dir + ", then start the daemon again."
		}
	}
	return &sandpitError{msg: msg, hint: hint}
}

// maxStartLog limits the part of the log that lastDaemonError reads.
const maxStartLog = 256 << 10

// lastDaemonError returns the error that sandpitd wrote to its log at path
// before it ended, after the first size bytes, or "". The line starts with
// "sandpitd: "; the other lines are JSON.
func lastDaemonError(path string, size int64) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	if fi, err := f.Stat(); err == nil {
		size = max(size, fi.Size()-maxStartLog)
	}
	b, err := io.ReadAll(io.NewSectionReader(f, size, maxStartLog))
	if err != nil {
		return ""
	}
	reason := ""
	for line := range strings.Lines(string(b)) {
		if s, ok := strings.CutPrefix(line, "sandpitd: "); ok {
			reason = clean(strings.TrimSpace(s))
		}
	}
	return reason
}

// apiDaemonPID returns the process ID that the local daemon gives over the
// API, or 0. A daemon that started with a full disk has no process ID in its
// PID file.
func apiDaemonPID(ctx context.Context, c *client.Client) int {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	info, err := c.SystemInfo(ctx)
	if err != nil || info.Pid == nil || *info.Pid <= 1 {
		return 0
	}
	return int(*info.Pid)
}
