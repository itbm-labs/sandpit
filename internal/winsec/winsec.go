// Package winsec reads and sets the Windows security data that Sandpit
// shares between packages: the SID of the user, the access token of a
// process, owner-only access lists for folders and named pipes, file locks
// and process checks.
//
// Most functions exist only on Windows. The rules that need no Windows
// call are portable, so that their tests run on each system: the SDDL
// texts, the peer rule (Info.CheckSameUser) and the checks of an access
// list (OtherWriters) and of a private folder (Security.PrivateDirProblem).
package winsec

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Well-known SIDs.
const (
	// SIDLocalSystem is the LocalSystem account (NT AUTHORITY\SYSTEM).
	SIDLocalSystem = "S-1-5-18"
	// SIDAdministrators is the group BUILTIN\Administrators.
	SIDAdministrators = "S-1-5-32-544"
	// SIDEveryone is the group Everyone.
	SIDEveryone = "S-1-1-0"
	// SIDCreatorOwner stands for the owner of a new object in an
	// inheritable entry of an access list (CREATOR OWNER).
	SIDCreatorOwner = "S-1-3-0"
	// SIDOwnerRights stands for the current owner of an object (OWNER
	// RIGHTS).
	SIDOwnerRights = "S-1-3-4"
)

// Mandatory integrity levels. The level is the last part of the integrity
// label SID of a token (S-1-16-<level>).
const (
	IntegrityUntrusted  uint32 = 0x0000
	IntegrityLow        uint32 = 0x1000
	IntegrityMedium     uint32 = 0x2000
	IntegrityMediumPlus uint32 = 0x2100
	IntegrityHigh       uint32 = 0x3000
	IntegritySystem     uint32 = 0x4000
)

// Info describes the access token of a process.
type Info struct {
	// SID is the user SID of the token, for example
	// S-1-5-21-1004336348-1177238915-682003330-1001.
	SID string
	// Restricted tells that the token has restricting SIDs
	// (IsTokenRestricted). Windows checks each access of such a token a
	// second time against these SIDs, so the process can do less than
	// its user. A token that only has disabled SIDs and no privileges is
	// not restricted in this sense.
	Restricted bool
	// AppContainer tells that the token is an AppContainer token.
	AppContainer bool
	// Integrity is the mandatory integrity level, for example
	// IntegrityMedium.
	Integrity uint32
}

// PeerError tells why a process may not use a resource of this user.
type PeerError struct {
	// SID is the user SID of the process. It is empty when the token has
	// no user.
	SID string
	// Reason is the rule that the process breaks.
	Reason string
}

func (e *PeerError) Error() string {
	sid := e.SID
	if sid == "" {
		sid = "none"
	}
	return "the process " + e.Reason + " (SID " + sid + ")"
}

// CheckSameUser checks that the token belongs to the user with the SID sid
// and has all the access of that user: it is not restricted, it is not an
// AppContainer token, and its integrity level is Medium or higher. The
// daemon API accepts only such a peer, so that a jailed process of the
// same user cannot use the API. The error is a *PeerError.
func (i Info) CheckSameUser(sid string) error {
	switch {
	case sid == "" || i.SID != sid:
		return &PeerError{SID: i.SID, Reason: "belongs to another user"}
	case i.Restricted:
		return &PeerError{SID: i.SID, Reason: "has a restricted token"}
	case i.AppContainer:
		return &PeerError{SID: i.SID, Reason: "runs in an AppContainer"}
	case i.Integrity < IntegrityMedium:
		return &PeerError{SID: i.SID, Reason: fmt.Sprintf("has an integrity level (0x%04x) below Medium", i.Integrity)}
	}
	return nil
}

// OwnerOnlySDDL returns a security descriptor in SDDL form that gives full
// access to the user with the SID sid and to LocalSystem, and to no one
// else. The access list is protected: it takes no entries from a parent.
// The daemon uses it for its named pipe.
func OwnerOnlySDDL(sid string) string {
	return "D:P(A;;GA;;;" + sid + ")(A;;GA;;;SY)"
}

// OwnerOnlyDirSDDL returns the security descriptor that MakeDir gives to a
// new folder and that ProtectDir sets on a folder: the user with the SID
// sid is the owner, and the protected access list gives full access to that
// user and to LocalSystem only. New files and folders in the folder take
// the same two entries.
func OwnerOnlyDirSDDL(sid string) string {
	return "O:" + sid + "D:P(A;OICI;FA;;;" + sid + ")(A;OICI;FA;;;SY)"
}

// ErrLocked tells that another process holds a file lock.
var ErrLocked = errors.New("the file is locked by another process")

// The ACE types of an access list (ACE_HEADER.AceType).
const (
	aceAllowed               = 0
	aceDenied                = 1
	aceAllowedCompound       = 4
	aceAllowedObject         = 5
	aceAllowedCallback       = 9
	aceDeniedCallback        = 10
	aceAllowedCallbackObject = 11
)

// ACE flags (ACE_HEADER.AceFlags).
const (
	// FlagObjectInherit: files in the folder take the entry.
	FlagObjectInherit = 0x01
	// FlagContainerInherit: folders in the folder take the entry.
	FlagContainerInherit = 0x02
	// FlagInheritOnly: the entry is only for new files and folders, not
	// for the folder itself.
	FlagInheritOnly = 0x08
	// FlagInherited: the entry came from the parent.
	FlagInherited = 0x10
)

// Access rights.
const (
	accessAddFile         = 0x00000002 // FILE_ADD_FILE, FILE_WRITE_DATA
	accessAddSubdirectory = 0x00000004 // FILE_ADD_SUBDIRECTORY, FILE_APPEND_DATA
	accessDeleteChild     = 0x00000040 // FILE_DELETE_CHILD
	accessDelete          = 0x00010000 // DELETE
	accessWriteDAC        = 0x00040000 // WRITE_DAC
	accessWriteOwner      = 0x00080000 // WRITE_OWNER
	accessGenericAll      = 0x10000000 // GENERIC_ALL
	accessGenericWrite    = 0x40000000 // GENERIC_WRITE

	// writeAccess are the rights that let a process change what is in a
	// folder (make, remove or rename entries), or change the access list
	// or the owner of the folder.
	writeAccess = accessAddFile | accessAddSubdirectory | accessDeleteChild | accessDelete |
		accessWriteDAC | accessWriteOwner | accessGenericAll | accessGenericWrite
)

// File attributes (FILE_ATTRIBUTE_*).
const (
	AttributeDirectory    = 0x00000010
	AttributeReparsePoint = 0x00000400
)

// ACE is one entry of an access list.
type ACE struct {
	// Type is the ACE type, for example 0 for an allow entry and 1 for a
	// deny entry.
	Type uint8
	// Flags are the ACE flags, for example FlagInheritOnly.
	Flags uint8
	// Mask holds the access rights of the entry.
	Mask uint32
	// SID is the SID of the entry. It is empty for an ACE type with no
	// simple SID field (the object and compound types).
	SID string
}

// allows tells if the ACE type gives access.
func (a ACE) allows() bool {
	switch a.Type {
	case aceAllowed, aceAllowedCompound, aceAllowedObject, aceAllowedCallback, aceAllowedCallbackObject:
		return true
	}
	return false
}

// name is the SID of the entry, or its type when it has no simple SID.
func (a ACE) name() string {
	if a.SID == "" {
		return fmt.Sprintf("(ACE type %d)", a.Type)
	}
	return a.SID
}

// Security is the owner and the access list of a file or folder.
type Security struct {
	// Owner is the SID of the owner. It is empty when the object has no
	// owner.
	Owner string
	// NullDACL tells that the object has no access list, which gives all
	// access to everyone.
	NullDACL bool
	// ACEs are the entries of the access list, in order.
	ACEs []ACE
	// Attributes are the Windows file attributes, for example
	// AttributeDirectory.
	Attributes uint32
}

// Writers returns the SIDs other than sid and the system accounts that
// can change the object (see OtherWriters). An object with no access list
// gives Everyone.
func (s Security) Writers(sid string) []string {
	if s.NullDACL {
		return []string{SIDEveryone}
	}
	return OtherWriters(s.ACEs, sid)
}

// PrivateDirProblem tells why the object is not a private folder of the
// user with the SID sid, or returns "" when it is one. A private folder is
// a folder and not a link, no other account can change what is in it (see
// Writers), and its owner is one of these:
//
//   - The user.
//   - The group Administrators. For a process with an elevated
//     administrator token, Windows makes this group the owner of each new
//     file and folder, so a folder that the user made in an elevated
//     terminal has this owner. Such an owner is no risk: a process gets
//     the rights of the group only with an elevated token, and such a
//     process can take each folder of the user anyway. A user with no
//     administrator rights cannot give a folder to the group.
//
// The access list decides in both cases. An owner that is another user is
// always a problem, because the owner can change the access list.
func (s Security) PrivateDirProblem(sid string) string {
	switch {
	case s.Attributes&AttributeReparsePoint != 0:
		return "is a symbolic link or a junction"
	case s.Attributes&AttributeDirectory == 0:
		return "is not a folder"
	case s.Owner == "":
		return "has no owner"
	case s.Owner != sid && s.Owner != SIDAdministrators:
		return "belongs to another user (SID " + s.Owner + ")"
	}
	if w := s.Writers(sid); len(w) > 0 {
		return "can be changed by other users (SID " + strings.Join(w, ", ") + ")"
	}
	return ""
}

// OtherWriters returns the SIDs that an allow entry of aces gives write
// access to (make, remove or rename entries, change the access list or the
// owner), in order and with no duplicates. It leaves out sid, LocalSystem,
// Administrators, CREATOR OWNER and OWNER RIGHTS: these accounts can
// change the object anyway. An entry for new files and folders only
// (FlagInheritOnly) counts too, because the files that the daemon makes
// later take it. Deny entries only take access away, so they do not count.
// An allow entry with no simple SID counts as "(ACE type N)".
func OtherWriters(aces []ACE, sid string) []string {
	var out []string
	for _, a := range aces {
		if !a.allows() || a.Mask&writeAccess == 0 {
			continue
		}
		if a.SID != "" && (a.SID == sid || slices.Contains(systemSIDs, a.SID)) {
			continue
		}
		if n := a.name(); !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

// systemSIDs can change each object of the user anyway, so their write
// access is no risk.
var systemSIDs = []string{SIDLocalSystem, SIDAdministrators, SIDCreatorOwner, SIDOwnerRights}

// SameProgram tells if the base name of the program path image is name.
// The case and a .exe suffix do not matter, as on Windows. Both \ and /
// separate the folders of image.
func SameProgram(image, name string) bool {
	base := strings.ToLower(image[strings.LastIndexAny(image, `\/`)+1:])
	return base != "" && strings.TrimSuffix(base, ".exe") == strings.TrimSuffix(strings.ToLower(name), ".exe")
}
