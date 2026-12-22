// Package diskusage measures the disk space that a folder tree uses. The
// gVisor driver and the sandpit-vmm helper both use it: with no root, the
// helper measures a sandbox disk in the user namespace of the sandbox,
// because the daemon cannot read all the folders that the guest makes. On
// Windows, the microVM driver uses it to measure the allocated clusters of
// the sparse disk image of a sandbox.
package diskusage
