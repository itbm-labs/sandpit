package daemon

import (
	"context"
	"runtime"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/paths"
)

// A runtime folder with a path that is too long for a socket gives an
// error that names the folder and the variable, before the daemon makes a
// folder or a log file.
func TestRunLongRuntimeDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the API uses a named pipe on Windows")
	}
	base := t.TempDir()
	err := Run(context.Background(), Options{Paths: paths.Paths{
		ConfigDir: base + "/config", DataDir: base + "/data", StateDir: base + "/state",
		RuntimeDir: base + "/" + strings.Repeat("r", 100),
	}})
	if err == nil || !strings.Contains(err.Error(), "is too long") || !strings.Contains(err.Error(), "Set SANDPIT_RUNTIME_DIR") {
		t.Fatalf("error %v", err)
	}
}
