package winjail

import (
	"errors"
	"fmt"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	modUserenv                    = windows.NewLazySystemDLL("userenv.dll")
	procCreateAppContainerProfile = modUserenv.NewProc("CreateAppContainerProfile")
	procDeriveAppContainerSid     = modUserenv.NewProc("DeriveAppContainerSidFromAppContainerName")
	procDeleteAppContainerProfile = modUserenv.NewProc("DeleteAppContainerProfile")
)

// hresult converts the HRESULT r to an error, or nil for success.
func hresult(r uintptr) error {
	if int32(r) >= 0 {
		return nil
	}
	return fmt.Errorf("HRESULT 0x%08x", uint32(r))
}

// EnsureProfile makes the AppContainer profile name when it does not
// exist, with no capabilities, and returns its SID. Give this SID access
// to the files of the helper with Grant.
func EnsureProfile(name string) (string, error) {
	sid, err := profileSID(name, true)
	if err != nil {
		return "", err
	}
	return sid.String(), nil
}

// profileSID returns the SID of the AppContainer profile name. With
// create, it makes the profile when it does not exist.
func profileSID(name string, create bool) (*windows.SID, error) {
	if !validProfileName(name) {
		return nil, fmt.Errorf("bad AppContainer profile name %q", name)
	}
	n, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	var sid *windows.SID
	if create {
		desc, err := windows.UTF16PtrFromString("Sandpit sandbox")
		if err != nil {
			return nil, err
		}
		r, _, _ := procCreateAppContainerProfile.Call(uintptr(unsafe.Pointer(n)), uintptr(unsafe.Pointer(n)),
			uintptr(unsafe.Pointer(desc)), 0, 0, uintptr(unsafe.Pointer(&sid)))
		switch err := hresult(r); {
		case err == nil:
			return freeSID(sid)
		case uint32(r) != hresultAlreadyExists:
			return nil, fmt.Errorf("make the AppContainer profile %s: %w", name, err)
		}
	}
	r, _, _ := procDeriveAppContainerSid.Call(uintptr(unsafe.Pointer(n)), uintptr(unsafe.Pointer(&sid)))
	if err := hresult(r); err != nil {
		return nil, fmt.Errorf("find the SID of the AppContainer profile %s: %w", name, err)
	}
	return freeSID(sid)
}

// freeSID copies a SID that Windows allocated to the Go heap, and frees
// the original with FreeSid.
func freeSID(sid *windows.SID) (*windows.SID, error) {
	if sid == nil {
		return nil, errors.New("no AppContainer SID")
	}
	defer windows.FreeSid(sid)
	return sid.Copy()
}

// DeleteProfile removes the AppContainer profile name. A profile that
// does not exist is no error. Revoke the grants first.
func DeleteProfile(name string) error {
	if !validProfileName(name) {
		return fmt.Errorf("bad AppContainer profile name %q", name)
	}
	n, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return err
	}
	r, _, _ := procDeleteAppContainerProfile.Call(uintptr(unsafe.Pointer(n)))
	if err := hresult(r); err != nil && !profileMissing(uint32(r)) {
		return fmt.Errorf("remove the AppContainer profile %s: %w", name, err)
	}
	return nil
}

// Access rights of a grant.
const (
	grantRead  = windows.FILE_GENERIC_READ | windows.FILE_GENERIC_EXECUTE
	grantWrite = grantRead | windows.FILE_GENERIC_WRITE | windows.DELETE
)

// Grant gives the SID sid (for example an AppContainer SID) access to the
// file or folder at path: read and execute access, and with write also
// write and delete access. On a folder, the entry also applies to all
// files and folders in it, now and later. Windows writes the entry into
// each file of the folder, so a large folder takes time. Grant does not
// follow a symbolic link or junction at path. A file with no access list
// (a NULL DACL) already gives all access to everyone, so Grant and Revoke
// do not change it.
func Grant(path, sid string, write bool) error {
	access := windows.ACCESS_MASK(grantRead)
	if write {
		access = grantWrite
	}
	return editACL(path, sid, windows.GRANT_ACCESS, access)
}

// Revoke removes the entries of the SID sid from the access list of the
// file or folder at path, and from all files and folders in it.
func Revoke(path, sid string) error {
	return editACL(path, sid, windows.REVOKE_ACCESS, 0)
}

// editACL adds or removes an entry of the access list of path.
func editACL(path, sid string, mode windows.ACCESS_MODE, access windows.ACCESS_MASK) error {
	trustee, err := windows.StringToSid(sid)
	if err != nil {
		return fmt.Errorf("read the SID %s: %w", sid, err)
	}
	// TrusteeValueFromSID gives the address as a number, which does not keep
	// the SID in memory.
	var pin runtime.Pinner
	pin.Pin(trustee)
	defer pin.Unpin()
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(p, windows.READ_CONTROL|windows.WRITE_DAC|windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return fmt.Errorf("open %s: %w", path, err)
	}
	defer windows.CloseHandle(h)
	var fi windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &fi); err != nil {
		return fmt.Errorf("read the attributes of %s: %w", path, err)
	}
	if fi.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return fmt.Errorf("%s is a symbolic link or a junction", path)
	}
	inherit := uint32(windows.NO_INHERITANCE)
	if fi.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
		inherit = windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT
	}
	sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("read the access list of %s: %w", path, err)
	}
	old, _, err := sd.DACL()
	switch {
	case errors.Is(err, windows.ERROR_OBJECT_NOT_FOUND) || err == nil && old == nil:
		// No access list (a NULL DACL) gives all access to everyone,
		// also to an AppContainer. A list made from no list holds only
		// the new entry, or no entry for Revoke, and so locks the user
		// out. Do not change the file.
		return nil
	case err != nil:
		return fmt.Errorf("read the access list of %s: %w", path, err)
	}
	acl, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{{
		AccessPermissions: access,
		AccessMode:        mode,
		Inheritance:       inherit,
		Trustee: windows.TRUSTEE{
			TrusteeForm:  windows.TRUSTEE_IS_SID,
			TrusteeType:  windows.TRUSTEE_IS_UNKNOWN,
			TrusteeValue: windows.TrusteeValueFromSID(trustee),
		},
	}}, old)
	if err != nil {
		return fmt.Errorf("change the access list of %s: %w", path, err)
	}
	info := windows.SECURITY_INFORMATION(windows.DACL_SECURITY_INFORMATION)
	if ctl, _, err := sd.Control(); err == nil && ctl&windows.SE_DACL_PROTECTED != 0 {
		info |= windows.PROTECTED_DACL_SECURITY_INFORMATION
	}
	if err := windows.SetSecurityInfo(h, windows.SE_FILE_OBJECT, info, nil, nil, acl, nil); err != nil {
		return fmt.Errorf("set the access list of %s: %w", path, err)
	}
	return nil
}
