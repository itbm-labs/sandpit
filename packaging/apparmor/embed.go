// Package apparmor holds the AppArmor profiles of Sandpit, so that sandpit
// setup can install them on a host that has no Sandpit package.
package apparmor

import _ "embed"

// Profiles is the text of the file sandpit in this folder. It has the paths
// of the binaries of a package.
//
//go:embed sandpit
var Profiles string
