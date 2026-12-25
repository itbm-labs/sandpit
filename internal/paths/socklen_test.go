package paths

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestCheckRuntimeDirLength(t *testing.T) {
	dir := func(n int) string { return "/" + strings.Repeat("r", n-1) }
	for _, tt := range []struct {
		goos string
		dir  string
		max  int
	}{
		{"linux", dir(79), 0},
		{"linux", dir(79) + "/", 0},
		{"linux", dir(80), 79},
		{"darwin", dir(75), 0},
		{"darwin", dir(76), 75},
		{"windows", dir(200), 0},
	} {
		err := checkDirLength(tt.goos, tt.dir)
		var le *LongDirError
		if errors.As(err, &le) != (tt.max > 0) || (le != nil && le.Max != tt.max) {
			t.Errorf("%s, %d bytes: %v, want a limit of %d", tt.goos, len(tt.dir), err, tt.max)
		}
	}
	err := checkDirLength("linux", dir(90)).(*LongDirError)
	if !strings.Contains(err.Error(), "it has 90 bytes, and the sockets in the folder allow at most 79") || !strings.Contains(err.Hint(), "SANDPIT_RUNTIME_DIR") {
		t.Errorf("error %q, hint %q", err, err.Hint())
	}
}

// The limit is the limit of the system: a helper socket in the longest
// folder works, and one byte more does not.
func TestSocketLimitOfTheSystem(t *testing.T) {
	limit := maxSocketPath(runtime.GOOS)
	if limit == 0 {
		t.Skip("no Unix socket for the API")
	}
	base, err := os.MkdirTemp("/tmp", "sp")
	if err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	listen := func(n int) error {
		run := base + "/" + strings.Repeat("r", n-len(base)-1)
		sock := filepath.Join(run, "sb/0123456789ab/helper.sock")
		if err := os.MkdirAll(filepath.Dir(sock), 0o700); err != nil {
			t.Fatal(err)
		}
		ln, err := net.Listen("unix", sock)
		if err != nil {
			return err
		}
		return ln.Close()
	}
	longest := limit - helperSocketRoom
	if err := listen(longest); err != nil {
		t.Errorf("a socket in a folder of %d bytes: %v", longest, err)
	}
	// Go allows one more byte on Linux: the kernel adds the zero byte.
	if err := listen(longest + 2); err == nil {
		t.Errorf("a socket in a folder of %d bytes works", longest+2)
	}
}
