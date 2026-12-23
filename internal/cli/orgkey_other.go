//go:build !windows

package cli

import "github.com/itbm-labs/sandpit/internal/orgpolicy"

// writeOrgKeyFiles writes a new key pair of "policy org keygen". On Unix,
// orgpolicy.WriteKeyFiles makes the secret key file with the mode 0600, so
// only the user can open it.
func writeOrgKeyFiles(pubFile, secFile string, pub, sec []byte) error {
	return orgpolicy.WriteKeyFiles(pubFile, secFile, pub, sec)
}
