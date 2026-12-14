//go:build unix

package credhelper

import (
	"os"
	"strings"
	"testing"
)

// TestOwnerRuleDaemonUser checks the owner rule for a daemon user that is
// not the user of the test. A file of the daemon user passes. A file of
// another user does not. A file of root always passes.
func TestOwnerRuleDaemonUser(t *testing.T) {
	rule := ownerRule{uid: 4242}
	dir := t.TempDir()
	p := ownHelper(t, dir, "fake")
	if os.Getuid() == 0 {
		if got := rule.check(p, false); got != "" {
			t.Errorf("a root file: %s", got)
		}
		if err := os.Chown(p, 4242, 0); err != nil {
			t.Fatal(err)
		}
		if got := rule.check(p, false); got != "" {
			t.Errorf("a file of the daemon user: %s", got)
		}
		if err := os.Chown(p, 4243, 0); err != nil {
			t.Fatal(err)
		}
	}
	if got := rule.check(p, false); !strings.Contains(got, "it must belong to user 4242") {
		t.Errorf("a file of another user: %q", got)
	}
}
