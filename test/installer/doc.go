// Package installer tests scripts/install.sh against a local HTTP server
// with made-up releases. The programs of these releases are small shell
// scripts, so the tests need no build of Sandpit.
//
// The tests also cover the parts of the release that the installer needs:
// .goreleaser.yaml and the scripts for the release key.
//
// The tests run the script with sh, and again with each other shell of
// shells that this computer has. SANDPIT_INSTALLER_SH selects one shell.
//
// The tests in system_test.go change the computer: they install and remove
// packages. They run only with SANDPIT_INSTALLER_SYSTEM=1, in the containers
// of scripts/test-installer.sh.
package installer
