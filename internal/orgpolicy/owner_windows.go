//go:build windows

package orgpolicy

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/itbm-labs/sandpit/internal/winsec"
)

// ownerRule tells who can own the files of a bundle. On Windows, it is
// SYSTEM, Administrators, TrustedInstaller and the SID sid. Production code
// uses rootOnly, which adds no SID. Tests set sid to their own SID, so
// that they can make bundles.
type ownerRule struct{ sid string }

// rootOnly trusts the system accounts only.
var rootOnly = ownerRule{}

// checkDir checks the folder of a bundle and the folders above it (see
// CheckOwner). It returns the clean path of the folder. A link or a
// junction is not allowed in the path.
func (r ownerRule) checkDir(dir string) (string, error) {
	clean := filepath.Clean(dir)
	if err := r.check(clean, winBundleFolder); err != nil {
		return "", err
	}
	for p := filepath.Dir(clean); ; p = filepath.Dir(p) {
		if err := r.check(p, winParentFolder); err != nil {
			return "", err
		}
		if p == filepath.Dir(p) {
			break
		}
	}
	return clean, nil
}

// checkSubdir checks a folder in the folder of the bundle: the keys
// folder. A missing folder gives an error that wraps fs.ErrNotExist.
func (r ownerRule) checkSubdir(path string) error { return r.check(path, winBundleFolder) }

// check reads the security of one object and checks it with winProblem.
func (r ownerRule) check(path string, kind int) error {
	sec, err := winsec.FileSecurity(path)
	if err != nil {
		return fmt.Errorf("check %s: %w", cleanText(path, 200), err)
	}
	if p := winProblem(sec, kind, r.sid); p != "" {
		return fmt.Errorf("%s %s", cleanText(path, 200), p)
	}
	return nil
}

// openFile opens a file of the bundle for reading, after it checks its
// security. A missing file gives an error that wraps fs.ErrNotExist.
func (r ownerRule) openFile(path string) (*os.File, error) {
	if _, err := os.Lstat(path); err != nil {
		return nil, err
	}
	if err := r.check(path, winBundleFile); err != nil {
		return nil, err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", cleanText(filepath.Base(path), 100), err)
	}
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		f.Close()
		return nil, fmt.Errorf("%s is not a regular file", cleanText(filepath.Base(path), 100))
	}
	return f, nil
}
