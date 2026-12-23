//go:build windows

package credhelper

import (
	"fmt"
	"slices"
	"strings"

	"github.com/itbm-labs/sandpit/internal/winsec"
)

// sidTrustedInstaller is the SID of the TrustedInstaller service (NT
// SERVICE\TrustedInstaller). It owns the system files of Windows.
const sidTrustedInstaller = "S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464"

// ownerRule tells which accounts can own a helper program and its
// folders: the daemon user (sid), SYSTEM, Administrators and
// TrustedInstaller.
type ownerRule struct {
	sid string
	err error
}

// defaultOwnerRule trusts the user of the daemon and the system accounts.
func defaultOwnerRule() ownerRule {
	sid, err := winsec.CurrentUserSID()
	return ownerRule{sid: sid, err: err}
}

// trusted tells if the SID can own a helper program or its folder.
func (r ownerRule) trusted(sid string) bool {
	switch sid {
	case winsec.SIDLocalSystem, winsec.SIDAdministrators, sidTrustedInstaller:
		return true
	}
	return sid != "" && sid == r.sid
}

// check checks the owner and the access list of a helper program (dir
// false) or of a folder (dir true). A symbolic link or a junction is not
// allowed, because the caller gives the path with no links. It returns
// the problem, or "".
func (r ownerRule) check(path string, dir bool) string {
	if r.err != nil {
		return fmt.Sprintf("cannot read the account of the daemon: %v", r.err)
	}
	sec, err := winsec.FileSecurity(path)
	if err != nil {
		return fmt.Sprintf("cannot examine %s: %v", path, pathErr(err))
	}
	kind := "the helper program"
	if dir {
		kind = "the folder"
	}
	switch {
	case sec.Attributes&winsec.AttributeReparsePoint != 0:
		return fmt.Sprintf("%s is a symbolic link or a junction", path)
	case dir && sec.Attributes&winsec.AttributeDirectory == 0:
		return fmt.Sprintf("%s is not a folder", path)
	case !dir && sec.Attributes&winsec.AttributeDirectory != 0:
		return fmt.Sprintf("%s is not a regular file", path)
	case !r.trusted(sec.Owner):
		owner := sec.Owner
		if owner == "" {
			owner = "no account"
		}
		return fmt.Sprintf("%s %s belongs to %s; it must belong to the daemon user, SYSTEM, Administrators or TrustedInstaller", kind, path, cleanText(owner, 100))
	}
	writers := slices.DeleteFunc(sec.Writers(r.sid), func(s string) bool { return s == sidTrustedInstaller })
	if len(writers) > 0 {
		for i, w := range writers {
			writers[i] = cleanText(w, 100)
		}
		return fmt.Sprintf("other accounts can change %s %s (%s)", kind, path, strings.Join(writers, ", "))
	}
	return ""
}
