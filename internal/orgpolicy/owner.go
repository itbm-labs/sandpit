package orgpolicy

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"

	"github.com/itbm-labs/sandpit/internal/winsec"
)

// CheckOwner checks that only an administrator can change the bundle in
// the folder dir:
//
//   - On Unix, the folder, the keys folder and each file of the bundle
//     belong to root (user ID 0), and the group and other users cannot
//     write to them. Each folder above dir belongs to root too. The group
//     and other users cannot write to such a folder, unless it has the
//     sticky bit (as /tmp has), which stops them from removing or
//     renaming the entries of root.
//   - On Windows, the owner of each of them is SYSTEM, Administrators or
//     TrustedInstaller, and no allow entry of the access list gives write
//     access to another account. In each folder above dir, no other
//     account can delete or rename an entry, or change the access list or
//     the owner.
//
// On Unix, a symbolic link in the path is followed, also a link in the
// target of another link. Each link must belong to root. Its target must
// pass the same checks, and so must the folder that holds the link. On
// Windows, a symbolic link or a junction in the path is an error. A file
// of the bundle must be a regular file, not a link, and the keys folder
// must not be a link. Load calls the same checks. A part of the bundle
// that is not there is not an error here: Load reports it.
func CheckOwner(dir string) error { return checkOwner(dir, rootOnly) }

func checkOwner(dir string, rule ownerRule) error {
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("the organisation policy folder %q is not an absolute path", dir)
	}
	real, err := rule.checkDir(dir)
	if err != nil {
		return err
	}
	for _, name := range []string{PolicyFile, SignatureFile} {
		if err := checkPart(real, name, rule); err != nil {
			return err
		}
	}
	kdir := filepath.Join(real, KeysDir)
	if err := rule.checkSubdir(kdir); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	names, err := readDirNames(kdir)
	if err != nil {
		return fmt.Errorf("read the folder %s: %w", KeysDir, err)
	}
	for _, n := range names {
		if isKeyName(n) {
			if err := checkPart(kdir, n, rule); err != nil {
				return err
			}
		}
	}
	return nil
}

// checkPart checks one file of the bundle. A missing file is not an
// error.
func checkPart(dir, name string, rule ownerRule) error {
	f, err := rule.openFile(filepath.Join(dir, name))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return f.Close()
}

// The SID of the TrustedInstaller service (NT SERVICE\TrustedInstaller).
// It owns the system files of Windows.
const sidTrustedInstaller = "S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464"

// The access rights that let an account replace the entries of a folder
// or the folder itself: DELETE, FILE_DELETE_CHILD, WRITE_DAC, WRITE_OWNER
// and GENERIC_ALL.
const (
	winDelete      = 0x00010000
	winDeleteChild = 0x00000040
	winWriteDAC    = 0x00040000
	winWriteOwner  = 0x00080000
	winGenericAll  = 0x10000000
	winReplace     = winDelete | winDeleteChild | winWriteDAC | winWriteOwner | winGenericAll
)

// winTrustedOwner tells if a SID can own the files of the bundle on
// Windows. extra is a SID that tests add, or "".
func winTrustedOwner(sid, extra string) bool {
	switch sid {
	case winsec.SIDLocalSystem, winsec.SIDAdministrators, sidTrustedInstaller:
		return true
	}
	return extra != "" && sid == extra
}

// The kinds of objects that winProblem checks.
const (
	winBundleFolder = iota // the folder of the bundle or the keys folder
	winParentFolder        // a folder above the folder of the bundle
	winBundleFile          // a file of the bundle
)

// winProblem checks the security of an object on Windows. It returns ""
// when the object passes, or the reason why it does not. extra is a SID
// that tests trust, or "".
func winProblem(sec winsec.Security, kind int, extra string) string {
	switch {
	case sec.Attributes&winsec.AttributeReparsePoint != 0:
		return "is a symbolic link or a junction"
	case kind == winBundleFile && sec.Attributes&winsec.AttributeDirectory != 0:
		return "is not a regular file"
	case kind != winBundleFile && sec.Attributes&winsec.AttributeDirectory == 0:
		return "is not a folder"
	case !winTrustedOwner(sec.Owner, extra):
		owner := sec.Owner
		if owner == "" {
			owner = "no account"
		}
		return fmt.Sprintf("belongs to %s; it must belong to SYSTEM, Administrators or TrustedInstaller", cleanText(owner, 100))
	case sec.NullDACL:
		return "has no access list, so each user can change it"
	}
	aces := sec.ACEs
	if kind == winParentFolder {
		// In a folder above the bundle, other accounts can add entries,
		// as in C:\ProgramData. They must not be able to replace or
		// remove an entry. An entry for new objects only does not apply
		// to the folder itself.
		aces = nil
		for _, a := range sec.ACEs {
			if a.Flags&winsec.FlagInheritOnly != 0 || a.Mask&winReplace == 0 {
				continue
			}
			a.Mask &= winReplace
			aces = append(aces, a)
		}
	}
	writers := slices.DeleteFunc(winsec.OtherWriters(aces, extra), func(s string) bool { return s == sidTrustedInstaller })
	if len(writers) > 0 {
		for i, w := range writers {
			writers[i] = cleanText(w, 100)
		}
		return fmt.Sprintf("can be changed by other accounts (%s); give write access to SYSTEM and Administrators only", strings.Join(writers, ", "))
	}
	return ""
}
