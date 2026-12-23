package winsec

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

const testSID = "S-1-5-21-1004336348-1177238915-682003330-1001"

func TestCheckSameUser(t *testing.T) {
	ok := Info{SID: testSID, Integrity: IntegrityMedium}
	if err := ok.CheckSameUser(testSID); err != nil {
		t.Fatalf("medium token of the user: %v", err)
	}
	high := ok
	high.Integrity = IntegrityHigh
	if err := high.CheckSameUser(testSID); err != nil {
		t.Fatalf("high token of the user: %v", err)
	}
	for name, tc := range map[string]struct {
		info   Info
		sid    string
		reason string
	}{
		"another user":     {Info{SID: "S-1-5-21-1-2-3-1002", Integrity: IntegrityMedium}, testSID, "another user"},
		"no user":          {Info{Integrity: IntegrityMedium}, testSID, "another user"},
		"no own SID":       {ok, "", "another user"},
		"restricted":       {Info{SID: testSID, Restricted: true, Integrity: IntegrityMedium}, testSID, "restricted"},
		"AppContainer":     {Info{SID: testSID, AppContainer: true, Integrity: IntegrityMedium}, testSID, "AppContainer"},
		"low integrity":    {Info{SID: testSID, Integrity: IntegrityLow}, testSID, "below Medium"},
		"untrusted":        {Info{SID: testSID, Integrity: IntegrityUntrusted}, testSID, "below Medium"},
		"case of the SID":  {Info{SID: strings.ToLower(testSID), Integrity: IntegrityMedium}, testSID, "another user"},
		"system as a peer": {Info{SID: SIDLocalSystem, Integrity: IntegritySystem}, testSID, "another user"},
	} {
		err := tc.info.CheckSameUser(tc.sid)
		var pe *PeerError
		if !errors.As(err, &pe) || !strings.Contains(pe.Reason, tc.reason) {
			t.Errorf("%s: error %v, want a PeerError that %s", name, err, tc.reason)
			continue
		}
		if !strings.Contains(err.Error(), "SID ") {
			t.Errorf("%s: the error %q names no SID", name, err)
		}
	}
}

func TestSDDL(t *testing.T) {
	if got, want := OwnerOnlySDDL(testSID), "D:P(A;;GA;;;"+testSID+")(A;;GA;;;SY)"; got != want {
		t.Errorf("OwnerOnlySDDL = %q, want %q", got, want)
	}
	if got, want := OwnerOnlyDirSDDL(testSID), "O:"+testSID+"D:P(A;OICI;FA;;;"+testSID+")(A;OICI;FA;;;SY)"; got != want {
		t.Errorf("OwnerOnlyDirSDDL = %q, want %q", got, want)
	}
}

func TestOtherWriters(t *testing.T) {
	const (
		fullAccess = 0x001f01ff // FILE_ALL_ACCESS
		readExec   = 0x001200a9 // FILE_GENERIC_READ | FILE_GENERIC_EXECUTE
		other      = "S-1-5-21-1-2-3-1002"
		users      = "S-1-5-32-545"
	)
	// The access list that a folder in %LOCALAPPDATA% takes.
	normal := []ACE{
		{Type: aceAllowed, Flags: FlagInherited | FlagObjectInherit | FlagContainerInherit, Mask: fullAccess, SID: SIDLocalSystem},
		{Type: aceAllowed, Flags: FlagInherited | FlagObjectInherit | FlagContainerInherit, Mask: fullAccess, SID: SIDAdministrators},
		{Type: aceAllowed, Flags: FlagInherited | FlagObjectInherit | FlagContainerInherit, Mask: fullAccess, SID: testSID},
		{Type: aceAllowed, Flags: FlagInheritOnly | FlagObjectInherit | FlagContainerInherit, Mask: accessGenericAll, SID: SIDCreatorOwner},
	}
	if got := OtherWriters(normal, testSID); len(got) != 0 {
		t.Errorf("normal list: %q", got)
	}
	// Read access for others is no risk.
	if got := OtherWriters(append(slices.Clone(normal), ACE{Type: aceAllowed, Mask: readExec, SID: users}), testSID); len(got) != 0 {
		t.Errorf("read access for Users: %q", got)
	}
	// A deny entry takes access away.
	if got := OtherWriters([]ACE{{Type: aceDenied, Mask: fullAccess, SID: other}}, testSID); len(got) != 0 {
		t.Errorf("deny entry: %q", got)
	}
	for name, tc := range map[string]struct {
		aces []ACE
		want []string
	}{
		"add files":         {[]ACE{{Type: aceAllowed, Mask: accessAddFile, SID: SIDEveryone}}, []string{SIDEveryone}},
		"add folders":       {[]ACE{{Type: aceAllowed, Mask: accessAddSubdirectory, SID: users}}, []string{users}},
		"delete child":      {[]ACE{{Type: aceAllowed, Mask: accessDeleteChild, SID: other}}, []string{other}},
		"delete":            {[]ACE{{Type: aceAllowed, Mask: accessDelete, SID: other}}, []string{other}},
		"write DAC":         {[]ACE{{Type: aceAllowed, Mask: accessWriteDAC, SID: other}}, []string{other}},
		"write owner":       {[]ACE{{Type: aceAllowed, Mask: accessWriteOwner, SID: other}}, []string{other}},
		"generic write":     {[]ACE{{Type: aceAllowed, Mask: accessGenericWrite, SID: other}}, []string{other}},
		"generic all":       {[]ACE{{Type: aceAllowed, Mask: accessGenericAll, SID: other}}, []string{other}},
		"inherit only":      {[]ACE{{Type: aceAllowed, Flags: FlagInheritOnly | FlagObjectInherit, Mask: fullAccess, SID: users}}, []string{users}},
		"callback entry":    {[]ACE{{Type: aceAllowedCallback, Mask: fullAccess, SID: other}}, []string{other}},
		"object entry":      {[]ACE{{Type: aceAllowedObject, Mask: fullAccess}}, []string{"(ACE type 5)"}},
		"no duplicates":     {[]ACE{{Type: aceAllowed, Mask: fullAccess, SID: other}, {Type: aceAllowed, Mask: accessDelete, SID: other}}, []string{other}},
		"order is kept":     {[]ACE{{Type: aceAllowed, Mask: fullAccess, SID: users}, {Type: aceAllowed, Mask: fullAccess, SID: other}}, []string{users, other}},
		"normal plus other": {append(slices.Clone(normal), ACE{Type: aceAllowed, Mask: fullAccess, SID: other}), []string{other}},
	} {
		if got := OtherWriters(tc.aces, testSID); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
	// With no own SID, an entry with no SID is still a writer.
	if got := OtherWriters([]ACE{{Type: aceAllowedCompound, Mask: fullAccess}}, ""); !slices.Equal(got, []string{"(ACE type 4)"}) {
		t.Errorf("compound entry: %q", got)
	}
}

func TestSecurityWriters(t *testing.T) {
	if got := (Security{NullDACL: true}).Writers(testSID); !slices.Equal(got, []string{SIDEveryone}) {
		t.Errorf("no access list: %q", got)
	}
	// An empty access list gives access to no one.
	if got := (Security{}).Writers(testSID); len(got) != 0 {
		t.Errorf("empty access list: %q", got)
	}
}

func TestSameProgram(t *testing.T) {
	for _, tc := range []struct {
		image, name string
		want        bool
	}{
		{`C:\Program Files\Sandpit\bin\sandpitd.exe`, "sandpitd", true},
		{`C:\Program Files\Sandpit\bin\SANDPITD.EXE`, "sandpitd", true},
		{`C:\Program Files\Sandpit\bin\sandpitd.exe`, "sandpitd.exe", true},
		{`C:/tools/sandpitd`, "sandpitd", true},
		{`sandpitd.exe`, "sandpitd", true},
		{`C:\Program Files\Sandpit\bin\sandpit.exe`, "sandpitd", false},
		{`C:\sandpitd\evil.exe`, "sandpitd", false},
		{`C:\bin\sandpitd2.exe`, "sandpitd", false},
		{`C:\bin\`, "sandpitd", false},
		{``, "", false},
	} {
		if got := SameProgram(tc.image, tc.name); got != tc.want {
			t.Errorf("SameProgram(%q, %q) = %v, want %v", tc.image, tc.name, got, tc.want)
		}
	}
}

func TestPrivateDirProblem(t *testing.T) {
	const other, users = "S-1-5-21-1004336348-1177238915-682003330-1002", "S-1-5-32-545"
	allow := func(sid string, mask uint32) ACE { return ACE{Type: aceAllowed, Mask: mask, SID: sid} }
	const full, read = 0x1f01ff, 0x1200a9
	// The entries that a folder in the profile of the user takes.
	profile := []ACE{allow(SIDLocalSystem, full), allow(SIDAdministrators, full), allow(testSID, full)}
	dir := func(owner string, aces ...ACE) Security {
		return Security{Owner: owner, ACEs: aces, Attributes: AttributeDirectory}
	}
	for _, tc := range []struct {
		name string
		sec  Security
		want string
	}{
		{"folder of the user", dir(testSID, profile...), ""},
		{"new folder of an elevated process", dir(SIDAdministrators, profile...), ""},
		{"others can read", dir(SIDAdministrators, append(slices.Clone(profile), allow(users, read))...), ""},
		// The owner Administrators does not hide a write entry.
		{"Administrators, Users can write", dir(SIDAdministrators, append(slices.Clone(profile), allow(users, 0x2))...), "other users (SID " + users},
		{"Administrators, another user has full access", dir(SIDAdministrators, allow(other, full)), "other users (SID " + other},
		{"Administrators, inherit-only entry", dir(SIDAdministrators, ACE{Type: aceAllowed, Flags: FlagInheritOnly, Mask: full, SID: other}), "other users"},
		{"Administrators, no access list", Security{Owner: SIDAdministrators, NullDACL: true, Attributes: AttributeDirectory}, "other users (SID " + SIDEveryone},
		{"folder of the user, Users can write", dir(testSID, append(slices.Clone(profile), allow(users, 0x2))...), "other users"},
		// The owner can change the access list, so another user as the
		// owner is refused also with a good list.
		{"folder of another user", dir(other, profile...), "another user (SID " + other},
		{"folder of the group Users", dir(users, profile...), "another user"},
		{"folder of LocalSystem", dir(SIDLocalSystem, profile...), "another user"},
		{"no owner", dir("", profile...), "no owner"},
		{"link", Security{Owner: testSID, Attributes: AttributeDirectory | AttributeReparsePoint}, "symbolic link"},
		{"link of Administrators", Security{Owner: SIDAdministrators, Attributes: AttributeDirectory | AttributeReparsePoint}, "symbolic link"},
		{"file", Security{Owner: testSID}, "not a folder"},
	} {
		got := tc.sec.PrivateDirProblem(testSID)
		if (got == "") != (tc.want == "") || !strings.Contains(got, tc.want) {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}
