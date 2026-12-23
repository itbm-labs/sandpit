package orgpolicy

import (
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/winsec"
)

// TestWinProblem checks the Windows rules with fixed security data, so
// that the test runs on each system.
func TestWinProblem(t *testing.T) {
	const (
		user     = "S-1-5-21-1-2-3-1001"
		users    = "S-1-5-32-545"
		authUser = "S-1-5-11"
		dir      = winsec.AttributeDirectory
	)
	adminFull := winsec.ACE{Type: 0, Mask: 0x1f01ff, SID: winsec.SIDAdministrators}
	systemFull := winsec.ACE{Type: 0, Mask: 0x1f01ff, SID: winsec.SIDLocalSystem}
	usersRead := winsec.ACE{Type: 0, Mask: 0x1200a9, SID: users}
	// FILE_ADD_FILE and FILE_ADD_SUBDIRECTORY, as C:\ProgramData gives
	// to Users.
	usersAdd := winsec.ACE{Type: 0, Flags: winsec.FlagContainerInherit, Mask: 0x6, SID: users}
	// Modify for new objects only, as C:\ gives to Authenticated Users.
	authModifyInherit := winsec.ACE{Type: 0, Flags: winsec.FlagInheritOnly | winsec.FlagContainerInherit | winsec.FlagObjectInherit, Mask: 0x1301bf, SID: authUser}
	usersDeleteChild := winsec.ACE{Type: 0, Mask: 0x40, SID: users}
	usersDenyWrite := winsec.ACE{Type: 1, Mask: 0x1f01ff, SID: users}
	trustedInstallerFull := winsec.ACE{Type: 0, Mask: 0x1f01ff, SID: sidTrustedInstaller}
	cases := []struct {
		name  string
		sec   winsec.Security
		kind  int
		extra string
		want  string
	}{
		{"bundle folder of Administrators", winsec.Security{Owner: winsec.SIDAdministrators, Attributes: dir, ACEs: []winsec.ACE{adminFull, systemFull, usersRead}}, winBundleFolder, "", ""},
		{"bundle folder of TrustedInstaller", winsec.Security{Owner: sidTrustedInstaller, Attributes: dir, ACEs: []winsec.ACE{trustedInstallerFull, usersRead}}, winBundleFolder, "", ""},
		{"bundle folder of SYSTEM with a deny entry", winsec.Security{Owner: winsec.SIDLocalSystem, Attributes: dir, ACEs: []winsec.ACE{systemFull, usersDenyWrite}}, winBundleFolder, "", ""},
		{"bundle folder of a user", winsec.Security{Owner: user, Attributes: dir, ACEs: []winsec.ACE{adminFull}}, winBundleFolder, "", "belongs to " + user},
		{"bundle folder of the test user", winsec.Security{Owner: user, Attributes: dir, ACEs: []winsec.ACE{adminFull}}, winBundleFolder, user, ""},
		{"bundle folder with no owner", winsec.Security{Attributes: dir}, winBundleFolder, "", "belongs to no account"},
		{"bundle folder with no access list", winsec.Security{Owner: winsec.SIDAdministrators, Attributes: dir, NullDACL: true}, winBundleFolder, "", "no access list"},
		{"bundle folder where Users can add files", winsec.Security{Owner: winsec.SIDAdministrators, Attributes: dir, ACEs: []winsec.ACE{adminFull, usersAdd}}, winBundleFolder, "", "other accounts (" + users + ")"},
		{"bundle folder with an inherit-only entry", winsec.Security{Owner: winsec.SIDAdministrators, Attributes: dir, ACEs: []winsec.ACE{adminFull, authModifyInherit}}, winBundleFolder, "", "other accounts (" + authUser + ")"},
		{"bundle folder is a junction", winsec.Security{Owner: winsec.SIDAdministrators, Attributes: dir | winsec.AttributeReparsePoint}, winBundleFolder, "", "symbolic link or a junction"},
		{"bundle folder is a file", winsec.Security{Owner: winsec.SIDAdministrators}, winBundleFolder, "", "is not a folder"},
		{"parent where Users can add files", winsec.Security{Owner: winsec.SIDLocalSystem, Attributes: dir, ACEs: []winsec.ACE{systemFull, adminFull, usersRead, usersAdd}}, winParentFolder, "", ""},
		{"parent with an inherit-only entry", winsec.Security{Owner: sidTrustedInstaller, Attributes: dir, ACEs: []winsec.ACE{trustedInstallerFull, authModifyInherit}}, winParentFolder, "", ""},
		{"parent where Users can delete entries", winsec.Security{Owner: winsec.SIDLocalSystem, Attributes: dir, ACEs: []winsec.ACE{systemFull, usersDeleteChild}}, winParentFolder, "", "other accounts (" + users + ")"},
		{"parent of a user", winsec.Security{Owner: user, Attributes: dir, ACEs: []winsec.ACE{systemFull}}, winParentFolder, "", "belongs to " + user},
		{"parent is a junction", winsec.Security{Owner: winsec.SIDLocalSystem, Attributes: dir | winsec.AttributeReparsePoint}, winParentFolder, "", "symbolic link or a junction"},
		{"file of Administrators", winsec.Security{Owner: winsec.SIDAdministrators, ACEs: []winsec.ACE{adminFull, usersRead}}, winBundleFile, "", ""},
		{"file that Users can write", winsec.Security{Owner: winsec.SIDAdministrators, ACEs: []winsec.ACE{adminFull, {Type: 0, Mask: 0x2, SID: users}}}, winBundleFile, "", "other accounts"},
		{"file is a folder", winsec.Security{Owner: winsec.SIDAdministrators, Attributes: dir}, winBundleFile, "", "is not a regular file"},
		{"file is a link", winsec.Security{Owner: winsec.SIDAdministrators, Attributes: winsec.AttributeReparsePoint}, winBundleFile, "", "symbolic link"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := winProblem(c.sec, c.kind, c.extra)
			if c.want == "" && got != "" || c.want != "" && !strings.Contains(got, c.want) {
				t.Fatalf("winProblem = %q; want %q", got, c.want)
			}
		})
	}
}

func TestWinTrustedOwner(t *testing.T) {
	for sid, want := range map[string]bool{
		winsec.SIDLocalSystem:    true,
		winsec.SIDAdministrators: true,
		sidTrustedInstaller:      true,
		winsec.SIDEveryone:       false,
		"S-1-5-32-545":           false,
		"":                       false,
	} {
		if got := winTrustedOwner(sid, ""); got != want {
			t.Errorf("winTrustedOwner(%q) = %v", sid, got)
		}
	}
	if !winTrustedOwner("S-1-5-21-9", "S-1-5-21-9") || winTrustedOwner("", "") {
		t.Error("the extra SID of a test")
	}
}
