// Temporary: starts and stops a small VM in a loop, with no Sandpit code.
import Foundation
import Virtualization
let a = CommandLine.arguments
let kernel = URL(fileURLWithPath: a[1]), dev = a[2] == "dev"
func log(_ s: String) { let f = ISO8601DateFormatter(); print(f.string(from: Date()), s); fflush(stdout); sync() }
final class D: NSObject, VZVirtualMachineDelegate {
  var done = false
  func guestDidStop(_ v: VZVirtualMachine) { log("guest stopped"); done = true }
  func virtualMachine(_ v: VZVirtualMachine, didStopWithError e: Error) { log("error \(e)"); done = true }
}
func config(_ n: Int) throws -> VZVirtualMachineConfiguration {
  let c = VZVirtualMachineConfiguration()
  c.platform = VZGenericPlatformConfiguration()
  let b = VZLinuxBootLoader(kernelURL: kernel)
  b.commandLine = "console=hvc0 panic=8 quiet"
  c.bootLoader = b
  c.cpuCount = 1; c.memorySize = 1 << 30
  let s = VZVirtioConsoleDeviceSerialPortConfiguration()
  s.attachment = VZFileHandleSerialPortAttachment(fileHandleForReading: FileHandle(forReadingAtPath: "/dev/null")!, fileHandleForWriting: FileHandle(forWritingAtPath: "/tmp/mini-console")!)
  c.serialPorts = [s]
  if dev {
    c.socketDevices = [VZVirtioSocketDeviceConfiguration()]
    c.entropyDevices = [VZVirtioEntropyDeviceConfiguration()]
    c.memoryBalloonDevices = [VZVirtioTraditionalMemoryBalloonDeviceConfiguration()]
    let fs = VZVirtioFileSystemDeviceConfiguration(tag: "boot")
    fs.share = VZSingleDirectoryShare(directory: VZSharedDirectory(url: URL(fileURLWithPath: "/tmp/mini-share"), readOnly: true))
    c.directorySharingDevices = [fs]
    var p: [Int32] = [0, 0]
    socketpair(AF_UNIX, SOCK_DGRAM, 0, &p)
    let nic = VZVirtioNetworkDeviceConfiguration()
    nic.attachment = VZFileHandleNetworkDeviceAttachment(fileHandle: FileHandle(fileDescriptor: p[0], closeOnDealloc: true))
    c.networkDevices = [nic]
    let disk = "/tmp/mini-\(n).img"
    FileManager.default.createFile(atPath: disk, contents: nil)
    truncate(disk, 1 << 31)
    c.storageDevices = [VZVirtioBlockDeviceConfiguration(attachment: try VZDiskImageStorageDeviceAttachment(url: URL(fileURLWithPath: disk), readOnly: false, cachingMode: .cached, synchronizationMode: .fsync))]
  }
  try c.validate()
  return c
}
FileManager.default.createFile(atPath: "/tmp/mini-console", contents: nil)
try? FileManager.default.createDirectory(atPath: "/tmp/mini-share", withIntermediateDirectories: true)
for n in 1...400 {
  log("boot \(n) create")
  autoreleasepool {
    let d = D()
    guard let c = try? config(n) else { log("bad configuration"); exit(1) }
    let vm = VZVirtualMachine(configuration: c); vm.delegate = d
    vm.start { r in if case .failure(let e) = r { log("start: \(e)"); d.done = true } else { log("runs") } }
    let end = Date().addingTimeInterval(10)
    while !d.done && Date() < end { RunLoop.main.run(until: Date().addingTimeInterval(0.1)) }
    if !d.done { var gone = false; vm.stop { e in log("stopped \(String(describing: e))"); gone = true }; while !gone { RunLoop.main.run(until: Date().addingTimeInterval(0.1)) } }
  }
  try? FileManager.default.removeItem(atPath: "/tmp/mini-\(n).img")
}
