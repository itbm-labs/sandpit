//go:build e2e

package paths

import (
	"os"
	"path/filepath"
)

// orgPolicyDirFromEnv tells if this build reads SANDPIT_ORG_POLICY_DIR.
// Only a test build (-tags e2e) does.
const orgPolicyDirFromEnv = true

// orgPolicyDirOverride returns SANDPIT_ORG_POLICY_DIR when it is an
// absolute path, else "". The end-to-end tests use it to give the daemon
// an organisation policy folder that they own.
func orgPolicyDirOverride() string {
	if d := os.Getenv("SANDPIT_ORG_POLICY_DIR"); filepath.IsAbs(d) {
		return filepath.Clean(d)
	}
	return ""
}
