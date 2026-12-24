import Foundation
import Virtualization
setbuf(stdout, nil)
print("isSupported:", VZVirtualMachine.isSupported)
let a = CommandLine.arguments
let cfg = VZVirtualMachineConfiguration()
cfg.cpuCount = 2
cfg.memorySize = 1024 * 1024 * 1024
let bl = VZLinuxBootLoader(kernelURL: URL(fileURLWithPath: a[1]))
bl.initialRamdiskURL = URL(fileURLWithPath: a[2])
bl.commandLine = "console=hvc0 panic=1"
cfg.bootLoader = bl
let ser = VZVirtioConsoleDeviceSerialPortConfiguration()
ser.attachment = VZFileHandleSerialPortAttachment(fileHandleForReading: nil, fileHandleForWriting: FileHandle.standardOutput)
cfg.serialPorts = [ser]
let share = VZVirtioFileSystemDeviceConfiguration(tag: "ws")
share.share = VZSingleDirectoryShare(directory: VZSharedDirectory(url: URL(fileURLWithPath: "/tmp"), readOnly: false))
cfg.directorySharingDevices = [share]
cfg.socketDevices = [VZVirtioSocketDeviceConfiguration()]
cfg.entropyDevices = [VZVirtioEntropyDeviceConfiguration()]
do { try cfg.validate(); print("validate: ok") } catch { print("validate:", error); exit(2) }
let vm = VZVirtualMachine(configuration: cfg)
vm.start { r in
  switch r { case .success: print("start: ok"); case .failure(let e): print("start:", e); exit(3) }
}
DispatchQueue.main.asyncAfter(deadline: .now() + 40) { print("\nstate after 40 s:", vm.state.rawValue); exit(0) }
RunLoop.main.run()
