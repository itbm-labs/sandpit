// Package vmm is sandpit-vmm, the jailed helper process of a sandbox.
//
// Phase 1 has the gVisor mode. The daemon (package backend/gvisor) starts
// sandpit-vmm in new user (rootless only), network and mount namespaces. The
// helper then:
//
//  1. Waits for the daemon to write the user namespace maps (rootless), and
//     executes itself again so that it is root in the new namespace.
//  2. Makes the TAP device and gives it the guest address and route.
//  3. Mounts the overlay root file system of the sandbox (template rootfs as
//     the lower layer, the sandbox disk as the upper layer).
//  4. Writes the OCI bundle and starts runsc with the systrap platform.
//  5. Listens on helper.sock, applies Landlock and seccomp to itself, and
//     runs the user-space network stack on the TAP device.
//
// The helper has no secrets and no outbound network.
//
// Phase 2 adds the libkrun mode on Linux and the Virtualization.framework
// mode on macOS to the same binary.
package vmm

// Main runs sandpit-vmm with the arguments (without the program name) and
// returns the exit code.
func Main(args []string) int { return main(args) }
