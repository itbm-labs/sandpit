package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/winsec"
)

// TestWindowsOrgKeyFiles checks that keygen makes the secret key file with
// an access list for the user and LocalSystem only, with no entry from the
// folder, and that it never writes over a file.
func TestWindowsOrgKeyFiles(t *testing.T) {
	dir := t.TempDir()
	pubFile, secFile := filepath.Join(dir, "acme.pub"), filepath.Join(dir, "acme.key")
	if err := writeOrgKeyFiles(pubFile, secFile, []byte("public\n"), []byte("secret\n")); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{pubFile: "public\n", secFile: "secret\n"} {
		if got, err := os.ReadFile(path); err != nil || string(got) != want {
			t.Errorf("%s: %q (%v)", path, got, err)
		}
	}
	sid, err := winsec.CurrentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	sec, err := winsec.FileSecurity(secFile)
	if err != nil {
		t.Fatal(err)
	}
	if sec.NullDACL || len(sec.ACEs) == 0 {
		t.Fatalf("the secret key file has no access list: %+v", sec)
	}
	const inherited = 0x10 // INHERITED_ACE
	for _, a := range sec.ACEs {
		if a.SID != sid && a.SID != winsec.SIDLocalSystem {
			t.Errorf("the secret key file gives access to %s: %+v", a.SID, sec.ACEs)
		}
		if a.Flags&inherited != 0 {
			t.Errorf("the secret key file has an entry from its folder: %+v", a)
		}
	}

	// No file is written over, and a refused key pair leaves no file.
	if err := writeOrgKeyFiles(filepath.Join(dir, "other.pub"), secFile, []byte("p"), []byte("s")); err == nil || !strings.Contains(err.Error(), "exists") {
		t.Errorf("existing secret key: %v", err)
	}
	if err := writeOrgKeyFiles(pubFile, filepath.Join(dir, "other.key"), []byte("p"), []byte("s")); err == nil || !strings.Contains(err.Error(), "exists") {
		t.Errorf("existing public key: %v", err)
	}
	for _, f := range []string{"other.pub", "other.key"} {
		if _, err := os.Lstat(filepath.Join(dir, f)); err == nil {
			t.Errorf("%s stays after a refusal", f)
		}
	}
	if got, _ := os.ReadFile(secFile); string(got) != "secret\n" {
		t.Errorf("the secret key file changed: %q", got)
	}
}
