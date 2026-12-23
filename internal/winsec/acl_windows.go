package winsec

import (
	"errors"
	"fmt"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

// openNoFollow opens the file or folder at path with the access rights
// access. It does not follow a symbolic link or junction at path: it
// opens the link itself.
func openNoFollow(path string, access uint32) (windows.Handle, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return windows.InvalidHandle, err
	}
	return windows.CreateFile(p, access,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
}

// attributes returns the file attributes of an open handle.
func attributes(h windows.Handle) (uint32, error) {
	var fi windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &fi); err != nil {
		return 0, err
	}
	return fi.FileAttributes, nil
}

// FileSecurity reads the owner, the access list and the attributes of the
// file or folder at path. It does not follow a symbolic link or junction
// at path: it reads the link itself, and Attributes has
// AttributeReparsePoint.
func FileSecurity(path string) (Security, error) {
	h, err := openNoFollow(path, windows.READ_CONTROL|windows.FILE_READ_ATTRIBUTES)
	if err != nil {
		return Security{}, fmt.Errorf("open %s: %w", path, err)
	}
	defer windows.CloseHandle(h)
	attrs, err := attributes(h)
	if err != nil {
		return Security{}, fmt.Errorf("read the attributes of %s: %w", path, err)
	}
	sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return Security{}, fmt.Errorf("read the access list of %s: %w", path, err)
	}
	s, err := securityOf(sd)
	if err != nil {
		return Security{}, fmt.Errorf("read the access list of %s: %w", path, err)
	}
	s.Attributes = attrs
	return s, nil
}

// securityOf reads the owner and the access list of a security
// descriptor.
func securityOf(sd *windows.SECURITY_DESCRIPTOR) (Security, error) {
	var s Security
	owner, _, err := sd.Owner()
	if err != nil {
		return Security{}, err
	}
	if owner != nil {
		s.Owner = owner.String()
	}
	dacl, _, err := sd.DACL()
	switch {
	case errors.Is(err, windows.ERROR_OBJECT_NOT_FOUND):
		s.NullDACL = true
		return s, nil
	case err != nil:
		return Security{}, err
	case dacl == nil:
		s.NullDACL = true
		return s, nil
	}
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			return Security{}, err
		}
		a := ACE{Type: ace.Header.AceType, Flags: ace.Header.AceFlags, Mask: uint32(ace.Mask)}
		switch a.Type {
		case aceAllowed, aceDenied, aceAllowedCallback, aceDeniedCallback:
			// These types have the SID right after the mask.
			a.SID = (*windows.SID)(unsafe.Pointer(&ace.SidStart)).String()
		}
		s.ACEs = append(s.ACEs, a)
	}
	return s, nil
}

// MakeDir makes the folder path with the owner and the access list of
// OwnerOnlyDirSDDL for the user with the SID sid. The folder has them from
// the start: there is no time in which it has the entries of its parent,
// or the owner Administrators that Windows gives to a new folder of a
// process with an elevated administrator token. The parent must exist.
// When path exists, also as a link, the error matches os.ErrExist and
// nothing changes. A drive that cannot keep the owner and the access list,
// for example a FAT drive, is an error, and MakeDir removes the folder.
func MakeDir(path, sid string) error {
	sd, err := windows.SecurityDescriptorFromString(OwnerOnlyDirSDDL(sid))
	if err != nil {
		return fmt.Errorf("make the access list for %s: %w", sid, err)
	}
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return &os.PathError{Op: "mkdir", Path: path, Err: err}
	}
	sa := windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(sa))
	if err := windows.CreateDirectory(p, &sa); err != nil {
		return &os.PathError{Op: "mkdir", Path: path, Err: err}
	}
	s, err := FileSecurity(path)
	switch {
	case err != nil:
	case s.Owner != sid || len(s.Writers(sid)) > 0:
		err = fmt.Errorf("the drive of %s does not keep the owner and the access list of a folder; use a folder on an NTFS or ReFS drive", path)
	default:
		return nil
	}
	// The folder is new, so it is empty.
	_ = windows.RemoveDirectory(p)
	return err
}

// ProtectDir makes the user with the SID sid the owner of the folder at
// path, and gives the folder the protected owner-only access list of
// OwnerOnlyDirSDDL: full access for that user and for LocalSystem, no
// entries from the parent, and the same entries for new files and folders
// in it. Files and folders that exist in it keep their access lists. It
// refuses a path that is a symbolic link, a junction or a file.
func ProtectDir(path, sid string) error {
	h, err := openNoFollow(path, windows.READ_CONTROL|windows.FILE_READ_ATTRIBUTES|windows.WRITE_DAC|windows.WRITE_OWNER)
	if err != nil {
		return fmt.Errorf("open %s: %w", path, err)
	}
	defer windows.CloseHandle(h)
	attrs, err := attributes(h)
	if err != nil {
		return fmt.Errorf("read the attributes of %s: %w", path, err)
	}
	switch {
	case attrs&AttributeReparsePoint != 0:
		return fmt.Errorf("%s is a symbolic link or a junction", path)
	case attrs&AttributeDirectory == 0:
		return fmt.Errorf("%s is not a folder", path)
	}
	sd, err := windows.SecurityDescriptorFromString(OwnerOnlyDirSDDL(sid))
	if err != nil {
		return fmt.Errorf("make the access list for %s: %w", sid, err)
	}
	owner, _, err := sd.Owner()
	if err != nil {
		return fmt.Errorf("make the access list for %s: %w", sid, err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return fmt.Errorf("make the access list for %s: %w", sid, err)
	}
	if err := windows.SetSecurityInfo(h, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		owner, nil, dacl, nil); err != nil {
		return fmt.Errorf("set the access list of %s: %w", path, err)
	}
	return nil
}
