// Package krun is the libkrun binding of sandpit-vmm on Linux. It turns a
// VM description (package vmm/vmspec) into libkrun calls and starts the VM.
// Only this package, and package vmm/vz on macOS, call a VMM. A move to the
// libkrun 2.0 API thus changes this package only.
//
// # Loading
//
// The binding uses libkrun v1.19.8 (the stable 1.x branch) or a later 1.x
// release. The binary does not link against libkrun. A C shim (shim.c)
// loads the libraries at run time with dlopen, so one sandpit-vmm binary
// also runs the gVisor backend on a host with no libkrun. The function
// types come from the vendored header include/libkrun.h.
//
// Open loads libkrunfw first, then libkrun, each by its absolute path. It
// refuses a relative path, so the dynamic loader never searches
// LD_LIBRARY_PATH or other folders for them. libkrun loads its kernel
// library by the name libkrunfw.so.5. Open makes sure that this name refers
// to the copy that it loaded. Open also makes sure that libkrun has all the
// functions that the binding uses, and it gives the name of a missing one.
//
// # Isolation
//
// The binding has no option that weakens the isolation:
//
//   - TSI is always off. The binding calls krun_disable_implicit_vsock,
//     then krun_add_vsock with no TSI features, then krun_add_vsock_port2
//     for the agent port, with libkrun as the listener. Without these
//     calls, libkrun adds TSI to a VM with no network card, and TSI sends
//     guest sockets to the host network past the gateway. The builder VM,
//     which has no network card, gets the same calls.
//   - Disk images are always raw. libkrun never probes the format of an
//     image, so the guest cannot make the host open other files.
//   - The boot folder is always read-only. A disk or a share is read-only
//     when the description says so.
//   - The network card has no offload features, so each frame is one plain
//     Ethernet frame for the user-space network stack.
//   - The implicit console is always off, so libkrun does not take the
//     standard streams of the helper. When the description has a console
//     descriptor, the guest kernel writes to a serial console on it.
//     The binding does not use a virtio console: in libkrun 1.19.8, a
//     virtio console with a pipe sends the kernel output to the libkrun
//     log, and it sets up SIGINT and SIGWINCH handlers in the process. The
//     serial console writes the bytes to the descriptor and sets up no
//     signal handler.
//
// # Calls
//
// Configure makes the libkrun calls in this order:
//
//  1. krun_create_ctx, krun_set_vm_config.
//  2. The agent vsock: krun_disable_implicit_vsock, krun_add_vsock(0),
//     krun_add_vsock_port2(port, socket, listen).
//  3. The boot folder: krun_disable_implicit_init, krun_add_virtiofs3 with
//     the root tag (read-only), krun_fs_add_overlay_file for /init.krun.
//  4. krun_add_disk3 for each disk.
//  5. krun_add_virtiofs4 for each share, with the simplified Linux
//     semantics: the guest keeps no attributes, so it sees the new size of
//     a file at once after a host write.
//  6. krun_add_net_unixgram, when the VM has a network card.
//  7. krun_disable_implicit_console, then krun_add_serial_console_default
//     and krun_set_kernel_console when the VM has a console. The kernel
//     console is ttyS0 on x86-64 and ttyAMA0 on Arm64.
//
// Start then calls krun_start_enter, and Free calls krun_free_ctx. Run is
// Configure and Start. Check is Configure and Free.
//
// # Process rules
//
// When the guest powers off, libkrun calls exit() for the whole process. A
// panic in libkrun stops the whole process too. For example, libkrun 1.19.8
// panics in krun_start_enter when it cannot open /dev/kvm, so the caller
// must check KVM first. The daemon therefore runs each VM in its own helper
// process. The helper applies its jail before it calls Start.
//
// Builds without cgo, and builds for other systems, have a stub. Its Open
// returns ErrUnsupported.
package krun
