// Package macos holds the files that the macOS release needs. sandpit setup
// signs sandpit-vmm again with the entitlements when they are missing.
package macos

import _ "embed"

// VMMEntitlements is the property list of the entitlements of sandpit-vmm.
//
//go:embed vz.entitlements
var VMMEntitlements string
