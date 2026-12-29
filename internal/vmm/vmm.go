// Package vmm is sandpit-vmm, the jailed helper process of a sandbox.
//
// In the gVisor mode ("sandpit-vmm gvisor"), the daemon (package
// backend/gvisor) starts sandpit-vmm in new user (rootless only), network
// and mount namespaces. The helper then:
//
//  1. Waits for the daemon to write the user namespace maps (rootless), and
//     executes itself again so that it is root in the new namespace.
//  2. Makes the TAP device and gives it the guest address and route.
//  3. Mounts the overlay root file system of the sandbox (template rootfs as
//     the lower layer, the sandbox disk as the upper layer). In review mode,
//     it also prunes and mounts the review overlay of the workspace (the
//     host workspace as the lower layer, <data>/review/upper as the upper
//     layer), and runsc binds its merged view at the workspace path.
//  4. Writes the OCI bundle and starts runsc with the systrap platform.
//  5. Listens on helper.sock, applies Landlock and seccomp to itself, and
//     runs the user-space network stack on the TAP device.
//
// In the libkrun mode ("sandpit-vmm krun", see helper_krun_linux.go), the
// helper holds one microVM. The microVM driver (package backend/microvm)
// starts it in a new network namespace with only lo and the unused fallback
// tunnels of the kernel. A rootless daemon also gives it a user namespace
// that maps only the user and the group of the daemon. The helper checks
// /dev/kvm, loads libkrun (package vmm/krun), and makes all libkrun calls
// but the start. It runs the user-space network
// stack on one end of a SOCK_DGRAM socket pair, and gives the other end to
// the network card of the VM. Then it applies its jail (Landlock,
// capabilities and seccomp, see jail_krun_linux.go) and gives the main
// thread to libkrun. The microVM driver starts this mode for each sandbox of
// the backend libkrun and for each builder VM of a base disk.
//
// The other commands are unpack, unpack-stack, rm, du, export, review-list,
// review-get, review-refresh, probe (also probe --krun) and connect. Run
// "sandpit-vmm help" for their arguments.
//
// The helper has no secrets and no outbound network.
//
// In the vz mode on macOS ("sandpit-vmm vz", see package vmm/vz), the
// helper holds one Virtualization.framework microVM, and it applies a
// Seatbelt profile to itself after the VM started.
package vmm

// Main runs sandpit-vmm with the arguments (without the program name) and
// returns the exit code.
func Main(args []string) int { return main(args) }
