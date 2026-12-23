//go:build !e2e

package paths

// orgPolicyDirFromEnv tells if this build reads SANDPIT_ORG_POLICY_DIR.
// Only a test build (-tags e2e) does.
const orgPolicyDirFromEnv = false

// orgPolicyDirOverride returns "": a release build has no variable that
// changes the organisation policy folder.
func orgPolicyDirOverride() string { return "" }
