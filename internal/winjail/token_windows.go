package winjail

import (
	"fmt"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/itbm-labs/sandpit/internal/winsec"
)

var procCreateRestrictedToken = windows.NewLazySystemDLL("advapi32.dll").NewProc("CreateRestrictedToken")

// disableMaxPrivilege is DISABLE_MAX_PRIVILEGE of CreateRestrictedToken:
// remove all privileges but SeChangeNotifyPrivilege.
const disableMaxPrivilege = 0x1

// tokenOwner is TOKEN_OWNER.
type tokenOwner struct {
	Owner *windows.SID
}

// tokenDefaultDACL is TOKEN_DEFAULT_DACL.
type tokenDefaultDACL struct {
	DefaultDacl *windows.ACL
}

// jailToken returns the primary token of the jail (see the package
// documentation). With an AppContainer SID ac, the token has no
// restricting SIDs, and its default access list also gives access to ac.
// The caller closes the token.
func jailToken(ac *windows.SID) (windows.Token, error) {
	var self windows.Token
	access := uint32(windows.TOKEN_DUPLICATE | windows.TOKEN_QUERY | windows.TOKEN_ASSIGN_PRIMARY | windows.TOKEN_ADJUST_DEFAULT)
	if err := windows.OpenProcessToken(windows.CurrentProcess(), access, &self); err != nil {
		return 0, fmt.Errorf("open the token of the daemon: %w", err)
	}
	defer self.Close()
	tu, err := self.GetTokenUser()
	if err != nil {
		return 0, fmt.Errorf("read the user of the token: %w", err)
	}
	user := tu.User.Sid.String()
	info, err := winsec.ReadToken(self)
	if err != nil {
		return 0, err
	}
	groups, err := self.GetTokenGroups()
	if err != nil {
		return 0, fmt.Errorf("read the groups of the token: %w", err)
	}
	var logon []string
	for _, g := range groups.AllGroups() {
		if g.Attributes&windows.SE_GROUP_LOGON_ID == windows.SE_GROUP_LOGON_ID {
			logon = append(logon, g.Sid.String())
		}
	}

	disable, err := sidList(disabledSIDs)
	if err != nil {
		return 0, err
	}
	var restrict []windows.SIDAndAttributes
	if ac == nil {
		if restrict, err = sidList(restrictingSIDs(user, logon)); err != nil {
			return 0, err
		}
	}
	var restrictPtr uintptr
	if len(restrict) > 0 {
		restrictPtr = uintptr(unsafe.Pointer(&restrict[0]))
	}
	var tok windows.Token
	r, _, e := procCreateRestrictedToken.Call(uintptr(self), disableMaxPrivilege,
		uintptr(len(disable)), uintptr(unsafe.Pointer(&disable[0])),
		0, 0,
		uintptr(len(restrict)), restrictPtr,
		uintptr(unsafe.Pointer(&tok)))
	runtime.KeepAlive(disable)
	runtime.KeepAlive(restrict)
	if r == 0 {
		return 0, fmt.Errorf("make a restricted token: %w", e)
	}
	if err := setupToken(tok, tu.User.Sid, min(info.Integrity, winsec.IntegrityMedium), ac); err != nil {
		tok.Close()
		return 0, err
	}
	return tok, nil
}

// sidList converts SID texts to the SID_AND_ATTRIBUTES list of
// CreateRestrictedToken.
func sidList(sids []string) ([]windows.SIDAndAttributes, error) {
	out := make([]windows.SIDAndAttributes, 0, len(sids))
	for _, s := range sids {
		sid, err := windows.StringToSid(s)
		if err != nil {
			return nil, fmt.Errorf("read the SID %s: %w", s, err)
		}
		out = append(out, windows.SIDAndAttributes{Sid: sid})
	}
	return out, nil
}

// setupToken sets the integrity level, the owner and the default access
// list of the jail token.
func setupToken(tok windows.Token, user *windows.SID, level uint32, ac *windows.SID) error {
	label, err := windows.StringToSid(fmt.Sprintf("S-1-16-%d", level))
	if err != nil {
		return err
	}
	tml := windows.Tokenmandatorylabel{Label: windows.SIDAndAttributes{Sid: label, Attributes: windows.SE_GROUP_INTEGRITY}}
	if err := windows.SetTokenInformation(tok, windows.TokenIntegrityLevel, (*byte)(unsafe.Pointer(&tml)), tml.Size()); err != nil {
		return fmt.Errorf("set the integrity level of the token: %w", err)
	}
	runtime.KeepAlive(label)

	owner := tokenOwner{Owner: user}
	if err := windows.SetTokenInformation(tok, windows.TokenOwner, (*byte)(unsafe.Pointer(&owner)), uint32(unsafe.Sizeof(owner))); err != nil {
		return fmt.Errorf("set the owner of the token: %w", err)
	}
	runtime.KeepAlive(user)

	system, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil {
		return err
	}
	trustees := []*windows.SID{user, system}
	if ac != nil {
		trustees = append(trustees, ac)
	}
	entries := make([]windows.EXPLICIT_ACCESS, 0, len(trustees))
	for _, sid := range trustees {
		entries = append(entries, windows.EXPLICIT_ACCESS{
			AccessPermissions: windows.GENERIC_ALL,
			AccessMode:        windows.GRANT_ACCESS,
			Inheritance:       windows.NO_INHERITANCE,
			Trustee: windows.TRUSTEE{
				TrusteeForm:  windows.TRUSTEE_IS_SID,
				TrusteeType:  windows.TRUSTEE_IS_UNKNOWN,
				TrusteeValue: windows.TrusteeValueFromSID(sid),
			},
		})
	}
	acl, err := windows.ACLFromEntries(entries, nil)
	if err != nil {
		return fmt.Errorf("make the default access list of the token: %w", err)
	}
	dacl := tokenDefaultDACL{DefaultDacl: acl}
	if err := windows.SetTokenInformation(tok, windows.TokenDefaultDacl, (*byte)(unsafe.Pointer(&dacl)), uint32(unsafe.Sizeof(dacl))); err != nil {
		return fmt.Errorf("set the default access list of the token: %w", err)
	}
	runtime.KeepAlive(acl)
	runtime.KeepAlive(trustees)
	return nil
}
