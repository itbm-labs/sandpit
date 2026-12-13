package helperproc

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestReadPIDFileWindows(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "helper.pid")
	if err := os.WriteFile(p, []byte(strconv.Itoa(1234)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pid, mtime, err := ReadPIDFile(p)
	if err != nil || pid != 1234 || mtime.IsZero() {
		t.Fatalf("ReadPIDFile = %d, %v, %v", pid, mtime, err)
	}
	if _, _, err := ReadPIDFile(dir); err == nil {
		t.Error("ReadPIDFile of a folder")
	}
	link := filepath.Join(dir, "link.pid")
	if err := os.Symlink(p, link); err == nil {
		if _, _, err := ReadPIDFile(link); err == nil {
			t.Error("ReadPIDFile follows a symbolic link")
		}
		if s := LogTail(link, 100); s != "" {
			t.Errorf("LogTail follows a symbolic link: %q", s)
		}
	}
	log := filepath.Join(dir, "vmm.log")
	if err := os.WriteFile(log, []byte("one\r\ntwo\x1b[31m\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := CleanLogTail(log, 100, 80); !strings.Contains(got, "\none") || strings.ContainsAny(got, "\r\x1b") {
		t.Errorf("CleanLogTail = %q", got)
	}
}
