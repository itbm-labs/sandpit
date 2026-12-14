//go:build windows

package orgpolicy

import (
	"strings"
	"testing"

	"github.com/itbm/sandpit/internal/winsec"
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
	err := CheckOwner(dir)
	if err == nil || !strings.Contains(err.Error(), "must belong to SYSTEM, Administrators or TrustedInstaller") {
		t.Fatalf("CheckOwner: %v", err)
	}
	if _, st := Load(dir, testNow); st.State != StateInvalid {
		t.Fatalf("Load: %+v", st)
	}
}
