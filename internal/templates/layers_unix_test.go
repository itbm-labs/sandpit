//go:build unix

package templates

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// TestSharedLayersUmask checks that the umask of the daemon does not change
// the mode of the root folder.
func TestSharedLayersUmask(t *testing.T) {
	for name, one := range map[string]bool{"shared": false, "one folder": true} {
		s, _, _ := openStackStore(t)
		src := filepath.Join(t.TempDir(), "layout")
		writeLayout(t, src, layerImages(t))
		old := syscall.Umask(0o077)
		tm, err := s.PullWith(t.Context(), "oci-layout:"+src+":base", PullOptions{OneFolder: one}, nil)
		syscall.Umask(old)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range tm.Rootfs() {
			if fi, err := os.Stat(d); err != nil || fi.Mode().Perm() != 0o755 {
				t.Errorf("%s: %s has the mode %v, %v", name, d, fi.Mode(), err)
			}
		}
	}
}
