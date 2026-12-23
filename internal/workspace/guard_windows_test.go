package workspace

import (
	"testing"

	"golang.org/x/sys/windows"

	"github.com/itbm-labs/sandpit/internal/winsec"
)

// folderLock takes rights on a folder away from the user of the test.
// Windows has no mode bits for this, so a lock is an access list. An entry
// that denies access also applies to an elevated process.
type folderLock struct {
	name  string
	apply func(t *testing.T, dir string)
}

// setAccess sets the access list of dir: the entries in deny, and then full
// access for the user, also for the files and folders in dir.
func setAccess(dir string, deny func(sid string) string) error {
	sid, err := winsec.CurrentUserSID()
	if err != nil {
		return err
	}
	sd, err := windows.SecurityDescriptorFromString("D:P" + deny(sid) + "(A;OICI;FA;;;" + sid + ")")
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil)
}

func aclLock(name string, deny func(sid string) string) folderLock {
	return folderLock{name, func(t *testing.T, dir string) {
		t.Helper()
		if err := setAccess(dir, deny); err != nil {
			t.Fatal(err)
		}
	}}
}

var (
	// lockRead denies FILE_LIST_DIRECTORY (0x1).
	lockRead = aclLock("not readable", func(sid string) string { return "(D;;0x1;;;" + sid + ")" })
	// lockWrite denies FILE_ADD_FILE, FILE_ADD_SUBDIRECTORY and
	// FILE_DELETE_CHILD (0x46) on the folder, and DELETE (0x10000) on the
	// files in it.
	lockWrite = aclLock("not writable", func(sid string) string {
		return "(D;;0x46;;;" + sid + ")(D;OIIO;0x10000;;;" + sid + ")"
	})
)

// unlockFolder gives the user all rights on dir and in it again.
func unlockFolder(dir string) { _ = setAccess(dir, func(string) string { return "" }) }

// needLocks does nothing: the locks have an effect on each user.
func needLocks(*testing.T) {}
