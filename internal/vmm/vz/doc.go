// Package vz is the Virtualization.framework helper of the microVM backend
// on macOS, "sandpit-vmm vz --config vmm.json". One helper process holds
// one microVM, the user-space network stack and helper.sock. The VMM
// itself runs in a process of Virtualization.framework that macOS starts
// for the helper.
//
// The helper does these steps:
//
//  1. It writes helper.pid, and it copies sandpit-init into the boot share
//     as bin/sandpit-init. The guest kernel starts it as PID 1.
//  2. It makes a SOCK_DGRAM socket pair for the network card. The VMM gets
//     one end (a file-handle network attachment), and the network stack
//     gets the other end (netstack.LinkDgram).
//  3. It makes a pipe for the guest console (hvc0). A goroutine copies the
//     console output into vmm.log, with a size limit.
//  4. It listens on helper.sock and on the agent socket in the guest
//     folder. Each connection to the agent socket goes to the vsock port
//     of the guest agent (VirtioSocketDevice.Connect). The VMM does not
//     make this socket itself, as libkrun does.
//  5. It configures the VM from vmspec.VM, validates the configuration and
//     starts the VM with the kernel command line of commandLine.
//  6. It applies its Seatbelt profile (sandbox_init). The profile refuses
//     IP networks, new processes, launchd jobs, LaunchServices, Apple
//     events, signals to other processes, writes out of the runtime
//     folder and reads in /Users and /Volumes out of the folders of the
//     sandbox. Only then does the helper serve the daemon, the agent
//     socket and the network stack.
//
// When the guest powers off, the VM stops and the helper ends with exit
// code 0. OpShutdown and SIGTERM stop the VM from the host.
//
// The binding to Virtualization.framework needs cgo and macOS (the files
// with the build constraint darwin && cgo). The rest of the helper is
// portable Unix code, so that the tests run on Linux with a fake VMM.
// Other builds of the helper fail with a clear error.
package vz
