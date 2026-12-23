//go:build windows

package orgpolicy

import (
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/winsec"
)

// testRule trusts the system accounts and the user of the test.
func testRule() ownerRule {
	sid, err := winsec.CurrentUserSID()
	if err != nil {
		panic(err)
	}
	return ownerRule{sid: sid}
}

// TestCheckOwnerProductionRuleWindows checks that a folder of the user
// fails the production rule: its owner is the user.
func TestCheckOwnerProductionRuleWindows(t *testing.T) {
	k := newTestKey(t)
	dir := bundleDir(t, k, minimalDoc)
	// In an elevated process, Windows makes the group Administrators the
	// owner of a new folder, and the production rule trusts that group. So
	// make the user the owner.
	sid, err := winsec.CurrentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	if err := winsec.ProtectDir(dir, sid); err != nil {
		t.Fatal(err)
	}
	err = CheckOwner(dir)
	if err == nil || !strings.Contains(err.Error(), "must belong to SYSTEM, Administrators or TrustedInstaller") {
		t.Fatalf("CheckOwner: %v", err)
	}
	if _, st := Load(dir, testNow); st.State != StateInvalid {
		t.Fatalf("Load: %+v", st)
	}
}
