package repofiles

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"testing"
)

// TestNixVendorHash checks vendorHash of the Nix package. Nix wants the hash of
// the folder that "go mod vendor" makes, so each change of a dependency changes
// it. The test needs no Nix.
func TestNixVendorHash(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the Nix package is for Linux")
	}
	const file = "packaging/nix/package.nix"
	m := regexp.MustCompile(`(?m)^  vendorHash = "(sha256-\S+)";$`).FindStringSubmatch(read(t, file))
	if m == nil {
		t.Fatalf("%s has no vendorHash", file)
	}
	dir := filepath.Join(t.TempDir(), "vendor")
	cmd := exec.Command("go", "mod", "vendor", "-o", dir)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOFLAGS=")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go mod vendor: %v\n%s", err, out)
	}
	h := sha256.New()
	narString(h, "nix-archive-1")
	if err := narNode(h, dir); err != nil {
		t.Fatal(err)
	}
	if want := "sha256-" + base64.StdEncoding.EncodeToString(h.Sum(nil)); m[1] != want {
		t.Errorf("go.mod has other dependencies than vendorHash in %s. Set it to %q", file, want)
	}
}

// narString writes a string of a NAR, the archive format of Nix: the length,
// the bytes, and zeros up to a multiple of eight bytes.
func narString(w io.Writer, texts ...string) {
	for _, s := range texts {
		var size [8]byte
		binary.LittleEndian.PutUint64(size[:], uint64(len(s)))
		w.Write(size[:])
		io.WriteString(w, s)
		w.Write(make([]byte, (8-len(s)%8)%8))
	}
}

// narNode writes a file or a folder of a NAR.
func narNode(w io.Writer, path string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	switch {
	case fi.Mode().IsRegular():
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		narString(w, "(", "type", "regular")
		if fi.Mode()&0o100 != 0 {
			narString(w, "executable", "")
		}
		narString(w, "contents", string(data), ")")
	case fi.IsDir():
		// ReadDir sorts the names by their bytes, as Nix does.
		entries, err := os.ReadDir(path)
		if err != nil {
			return err
		}
		narString(w, "(", "type", "directory")
		for _, e := range entries {
			narString(w, "entry", "(", "name", e.Name(), "node")
			if err := narNode(w, filepath.Join(path, e.Name())); err != nil {
				return err
			}
			narString(w, ")")
		}
		narString(w, ")")
	default:
		return fmt.Errorf("%s is not a file or a folder", path)
	}
	return nil
}
