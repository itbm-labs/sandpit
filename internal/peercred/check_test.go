package peercred

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/winsec"
)

// TestCheckSID checks the peer rule of Windows on each system: the rule
// needs no Windows call.
func TestCheckSID(t *testing.T) {
	const me = "S-1-5-21-1004336348-1177238915-682003330-1001"
	const other = "S-1-5-21-1004336348-1177238915-682003330-1002"
	full := Cred{PID: 42, UID: -1, GID: -1, SID: me, Integrity: winsec.IntegrityMedium}
	for _, tc := range []struct {
		name         string
		cred         Cred
		api, jailed  error
		apiReasonSub string
	}{
		{name: "same user", cred: full},
		{name: "elevated", cred: Cred{SID: me, Integrity: winsec.IntegrityHigh}},
		{name: "another SID", cred: Cred{SID: other, Integrity: winsec.IntegrityMedium}, api: ErrWrongUser, jailed: ErrWrongUser, apiReasonSub: "another user"},
		{name: "LocalSystem", cred: Cred{SID: winsec.SIDLocalSystem, Integrity: winsec.IntegritySystem}, api: ErrWrongUser, jailed: ErrWrongUser, apiReasonSub: "another user"},
		{name: "restricted token", cred: Cred{SID: me, Restricted: true, Integrity: winsec.IntegrityMedium}, api: ErrLimitedPeer, apiReasonSub: "restricted"},
		{name: "AppContainer", cred: Cred{SID: me, AppContainer: true, Integrity: winsec.IntegrityLow}, api: ErrLimitedPeer, apiReasonSub: "AppContainer"},
		{name: "low integrity", cred: Cred{SID: me, Integrity: winsec.IntegrityLow}, api: ErrLimitedPeer, apiReasonSub: "below Medium"},
		{name: "untrusted", cred: Cred{SID: me}, api: ErrLimitedPeer, apiReasonSub: "below Medium"},
	} {
		err := checkSID(tc.cred, me, false)
		if !errors.Is(err, tc.api) || (tc.api == nil) != (err == nil) {
			t.Errorf("%s: API rule gives %v, want %v", tc.name, err, tc.api)
		}
		if tc.api != nil {
			var pe *winsec.PeerError
			if !errors.As(err, &pe) || pe.SID != tc.cred.SID || !strings.Contains(pe.Reason, tc.apiReasonSub) {
				t.Errorf("%s: error %v, want a PeerError with %q", tc.name, err, tc.apiReasonSub)
			}
		}
		if err := checkSID(tc.cred, me, true); !errors.Is(err, tc.jailed) || (tc.jailed == nil) != (err == nil) {
			t.Errorf("%s: jailed rule gives %v, want %v", tc.name, err, tc.jailed)
		}
	}
	// With no SID of this process, each peer is refused.
	if err := checkSID(full, "", false); !errors.Is(err, ErrWrongUser) {
		t.Errorf("no own SID: %v", err)
	}
	if err := checkSID(full, "", true); !errors.Is(err, ErrWrongUser) {
		t.Errorf("no own SID, jailed: %v", err)
	}
}

// TestCheckUID checks the rule of Linux and macOS: the same UID or root.
func TestCheckUID(t *testing.T) {
	if os.Getuid() < 0 {
		t.Skip("this system has no user IDs")
	}
	for _, tc := range []struct {
		uid  int
		want error
	}{
		{os.Getuid(), nil},
		{0, nil},
		{os.Getuid() + 1, ErrWrongUser},
	} {
		cr := Cred{UID: tc.uid}
		if err := cr.CheckSameUser(); !errors.Is(err, tc.want) || (tc.want == nil) != (err == nil) {
			t.Errorf("uid %d: %v, want %v", tc.uid, err, tc.want)
		}
		if err := checkCred(cr, true); !errors.Is(err, tc.want) || (tc.want == nil) != (err == nil) {
			t.Errorf("uid %d, jailed: %v, want %v", tc.uid, err, tc.want)
		}
	}
	// A credential with no user ID and no SID fails closed, also when
	// os.Getuid gives -1 (Windows).
	if err := (Cred{UID: -1, GID: -1}).CheckSameUser(); !errors.Is(err, ErrWrongUser) {
		t.Errorf("no user ID and no SID: %v", err)
	}
	// A credential with a SID on a system with no SIDs fails closed.
	if err := (Cred{SID: "S-1-5-18"}).CheckSameUser(); err == nil {
		t.Error("a SID credential passes on a system with no SIDs")
	}
}
