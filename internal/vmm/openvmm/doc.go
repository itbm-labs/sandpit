// Package openvmm is the OpenVMM helper of the microVM backend on Windows,
// "sandpit-vmm openvmm --config vmm.json". One helper process holds the
// user-space network stack and helper.sock. The VMM of the microVM runs in
// a child process of the helper, openvmm.exe, on the Windows Hypervisor
// Platform (WHP).
//
// The helper does these steps:
//
//  1. On Windows, it keeps the handle of the job object that the daemon
//     gave to it (winjail.TakeJob). The job ends, with openvmm.exe, when
//     the helper ends.
//  2. It writes helper.pid, and it copies sandpit-init into the boot share
//     as bin/sandpit-init. The guest kernel starts it as PID 1.
//  3. It listens on helper.sock and on the agent socket in the guest
//     folder. Each connection to the agent socket goes to the vsock port
//     of the guest agent through the hybrid vsock socket of openvmm.exe
//     (DialHybrid).
//  4. It starts openvmm.exe with the command line of Args. The child gets
//     a fixed environment (OPENVMM_LOG=warn and SystemRoot), no console
//     window, and a pipe as its standard input. openvmm.exe stops the VM
//     and ends when its standard input ends, so the helper keeps the pipe
//     open until it stops the VM.
//  5. It copies the guest console (a Unix socket of openvmm.exe) and the
//     output of openvmm.exe into vmm.log. The text is guest data, so each
//     line is cleaned, and the log has a size limit.
//  6. The VMM has no network card for the guest. sandpit-init makes a TAP
//     device and sends its Ethernet frames over vsock port
//     guestproto.NetVsockPort. After the guest agent takes its first
//     connection, the helper connects to that port and gives the
//     connection to its network stack (netstack.LinkStream). When the
//     connection ends, the helper connects again, with a pause that
//     grows.
//
// When the guest powers off, openvmm.exe ends with exit code 0 and the
// helper ends with exit code 0. A guest reset (exit code 3), a guest crash
// (exit code 4) and other exit codes end the helper with exit code 1.
// OpShutdown and SIGTERM stop the VM from the host: the helper closes the
// standard input of openvmm.exe, and it ends the process when the VM does
// not stop in time.
//
// The command line of openvmm.exe never has a network card (--net,
// --virtio-net, --nic), a management socket (--rpc), a display or Hyper-V
// enlightenments. So the network stack of the helper stays the only peer of
// the guest network. The helper makes no listener for vsock connections
// from the guest (vsock.sock_<port>), so a connection that the guest
// starts has no peer on the host.
//
// The helper code is portable: the tests run on Linux with a fake
// openvmm.exe. Only the job handle, the creation flags of the child and the
// checks of the probe need Windows.
package openvmm
