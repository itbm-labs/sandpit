//go:build linux

package sandbox

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/docker/sandbox-kit-spec/v3/spec"
)

// TestReadImageSkillsFIFO checks that a FIFO at the path of a skills
// folder in the root file system of a template gives no names, and that
// the daemon does not open it. The unpack of a kit layer makes FIFOs, and
// an open of a FIFO waits for a writer.
func TestReadImageSkillsFIFO(t *testing.T) {
	te := newTestEnv(t)
	rootfs := realTempDir(t)
	home := filepath.Join(rootfs, "home", "agent")
	if err := os.MkdirAll(filepath.Join(home, "skills", "review"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(home, "fifo"), 0o644); err != nil {
		t.Skipf("make a FIFO: %v", err)
	}
	if err := os.Symlink("fifo", filepath.Join(home, "to-fifo")); err != nil {
		t.Fatal(err)
	}
	done := make(chan map[string]map[string]bool, 1)
	go func() {
		done <- te.mi.readImageSkills("sb", []string{rootfs}, []spec.AgentSkillsCapability{
			skillsDest("/home/agent/fifo", "readonly"),
			skillsDest("/home/agent/to-fifo", "readonly"),
			skillsDest("/home/agent/skills", "readonly"),
		})
	}()
	select {
	case got := <-done:
		if len(got["/home/agent/fifo"]) != 0 || len(got["/home/agent/to-fifo"]) != 0 || !got["/home/agent/skills"]["review"] {
			t.Errorf("names %v", got)
		}
	case <-time.After(10 * time.Second):
		// Open the FIFO for writing, so that the read of the test ends.
		if f, err := os.OpenFile(filepath.Join(home, "fifo"), os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			f.Close()
		}
		t.Fatal("readImageSkills waits on the FIFO")
	}
}
