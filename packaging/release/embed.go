// Package release holds the public keys that sign the releases of Sandpit,
// so that sandpit upgrade can check a release before it installs it.
package release

import _ "embed"

// AllowedSigners is the text of the file allowed_signers in this folder.
//
//go:embed allowed_signers
var AllowedSigners string
