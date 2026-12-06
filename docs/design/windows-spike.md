# Sandpit Windows spike

This document is for contributors. It tells how to run the Windows spike,
what each check shows and which fallback to choose when a check fails. It
also records the results. The OpenVMM backend on Windows depends on these
results, so run the spike before you change that backend.

## Why the spike is necessary

On Windows, the microVM backend runs each sandbox in `openvmm.exe` on the
Windows Hypervisor Platform (WHP). The design uses facts from the OpenVMM
source code. Only a Windows host with WHP can show that these facts are
true with the Sandpit guest kernel.

The script `scripts/windows/spike.ps1` boots the Sandpit guest kernel in
`openvmm.exe`. The guest runs a small test init,
`internal/vmm/testdata/smokeinit`, in place of `sandpit-init`. The script
does checks S1 to S10 and writes the results to `spike.json`.

## Facts from the OpenVMM source

These facts come from the OpenVMM source code and its guide. The spike
checks the facts that have an effect on the backend.

| Fact | Effect on Sandpit |
| --- | --- |
| `--single-process` stops the mesh child process. Each process runs one VM. | The helper starts one `openvmm.exe` for each sandbox, with `--single-process`. |
| COM1 goes to the terminal by default. `--virtio-console listen=PATH` listens on a Unix socket. | The helper gives `--com1 none` and reads the guest console from the socket. |
| When the standard input is not a terminal, OpenVMM reads commands from it. When the standard input ends, OpenVMM stops the VM and ends. This is also true for the `NUL` device. | The helper must give `openvmm.exe` a pipe as its standard input and keep the pipe open. When the helper closes the pipe, the VM stops. |
| `--virtio-vsock-path BASE` is a hybrid vsock. The host connects to the Unix socket `BASE` and writes `CONNECT <port>` and a newline. | The helper reaches the guest agent on port 1024 through this socket. |
| The answer to `CONNECT` is `OK <port>` and a newline. The port is the local port on the host side, not the guest port. | The helper accepts only `OK`, a space and digits. It does not compare the number with the guest port. |
| The values of `--virtio-fs` and `--virtio-blk` are split at each comma. | A path with a comma does not work. The script refuses an output folder with a comma. |
| For a Linux direct boot, OpenVMM adds `panic=-1 debug` and a `console=` value to the kernel command line. | The kernel command line of the helper must not depend on these values. |
| `--guest-shutdown-action exit` ends `openvmm.exe` with exit code 0 when the guest powers off. `--guest-reset-action exit:3` and `--guest-crash-action exit:4` give the exit codes 3 and 4. | The helper knows from the exit code why the VM stopped. |
| OpenVMM has no network card that sends all frames to one peer on the host. `consomme` is a NAT that opens host sockets itself. `dio` needs a Hyper-V switch. `tap` works only on Linux. | The guest gets its network over vsock. A TAP device `eth0` in the guest sends its Ethernet frames over vsock port 1025 to the gateway. The gateway stays the only peer of the guest. |
| A Unix socket path on Windows has a maximum of 107 bytes. | Keep the run folders short. The script stops when a socket path is too long. |

## Guest kernel options

All guests use the same kernel configuration,
`packaging/guest/sandpit.config`. The Windows backend needs `CONFIG_TUN`.
Review mode and `sandpit template save` need the two overlay options on all
backends. `packaging/guest/build-kernel.sh` stops when one of these lines is
not in `sandpit.config`. It also stops when the final `.config` does not
have the value.

| Option | Value | Reason |
| --- | --- | --- |
| `CONFIG_TUN` | `y` | `sandpit-init` makes the TAP device `eth0` for the network over vsock. |
| `CONFIG_OVERLAY_FS_REDIRECT_DIR` | not set | The overlay must not write redirect entries in the upper layer. Review mode and `sandpit template save` read the upper layer. |
| `CONFIG_OVERLAY_FS_METACOPY` | not set | The overlay must not write metacopy entries. Each file in the upper layer must hold all of its data. |

The two overlay options set the default of the overlay mount options
`redirect_dir` and `metacopy`. The root overlay of a microVM does not give
these mount options, so it makes no redirect or metacopy entries.
`CONFIG_OVERLAY_FS_METACOPY` selects `CONFIG_OVERLAY_FS_REDIRECT_DIR`. Thus
`CONFIG_OVERLAY_FS_REDIRECT_DIR` is off only when
`CONFIG_OVERLAY_FS_METACOPY` is also off.

## What you need

- A Windows 11 x64 host for checks S1 to S8 and S10. For check S9, you
  need a Windows 11 Arm64 host.
- The Windows Hypervisor Platform. The steps below turn it on.
- PowerShell 7.2 or later (`pwsh`). Windows PowerShell 5.1 does not work.
- `openvmm.exe`, built from the OpenVMM source. Record the commit.
- The Sandpit guest kernel of the host architecture: `vmlinux` on x64, or
  `Image` on Arm64. Get it from the guest artefacts of a release, or build
  it with `packaging/guest/build-kernel.sh` on Linux.
- Go, to build the test init. If you do not have Go, build the init on
  another computer and give it with `-Init`.
- A copy of this repository.

The script does not need administrator rights. Only the step that turns on
WHP needs them.

## Run the spike

1. Open PowerShell as an administrator.
2. Turn on the Windows Hypervisor Platform:

   ```powershell
   Enable-WindowsOptionalFeature -Online -FeatureName HypervisorPlatform
   ```

3. Restart the computer.
4. Open PowerShell 7 as a normal user. Do not use an administrator window.
5. Go to the folder of the repository.
6. Run the script. Give the paths of the kernel and of `openvmm.exe`:

   ```powershell
   pwsh -File scripts\windows\spike.ps1 -Kernel C:\guest\vmlinux -OpenVMM C:\openvmm\openvmm.exe
   ```

7. Read the table at the end of the output. The script also writes the
   path of `spike.json`.
8. Copy the results into the section "Results" of this document.
9. Do the checks that the script cannot do. See "Checks to do by hand".

The script ends with exit code 0 when no check has the result `fail` or
`error`. Otherwise, it ends with exit code 1.

To run only some checks, give `-Checks`, for example `-Checks S1,S2,S3`.
To see all parameters, run `Get-Help scripts\windows\spike.ps1 -Full`.

## The VMs of the script

The script starts these VMs, one after the other:

| VM | Mode | Checks |
| --- | --- | --- |
| `a` | Normal process | S1, S2, S3, S4, S5, S6, S9 and S10 |
| `b` | Normal process, with the same workspace share as `a` | S6 (the file mode stays) and S10 (a second start time) |
| `jail-r` | Restricted token and job object | S7 (a) |
| `jail-ac` | AppContainer with no capabilities | S7 (b) |

Each VM has these devices:

- A read-only virtio-fs share `sandpit-boot`, which is the root file
  system. It holds the test init as `/bin/sandpit-init`.
- A read-write virtio-fs share `m0` with `uid=1000,gid=1000,metadata`. This
  is the workspace share.
- Two sparse raw disks of 64 MiB: `base.img` (read-only, serial
  `sandpit-base`) and `disk.img` (serial `sandpit-rw`).
- A virtio-vsock device with the hybrid socket `vsock.sock`.
- A virtio console and a virtio random number source.

The test init writes "report" lines to the kernel log. The script reads
them from the guest console.

## Checks

| Id | Check | Pass | What the script does |
| --- | --- | --- | --- |
| S1 | Direct boot with `--single-process`, `--com1 none` and `--virtio-console listen=...` | The init runs and all CPUs come up. | Compares the number of CPUs in the kernel log and in the report of the init with `-Cpus`. |
| S2 | Root file system on a read-only virtio-fs share (`rootfstype=virtiofs`); exec bit of `/bin/sandpit-init` | The guest boots. | Looks for the start message of the init. Looks for the kernel errors "Failed to execute" and "VFS:". Records the mode of the init file. |
| S3 | Hybrid vsock `CONNECT 1024` to the guest agent | `OpHello` answers. | Writes `CONNECT 1024`, checks the `OK` line and sends `OpHello` in a yamux session. Checks the protocol version and the agent name. |
| S4 | Ethernet frames over vsock: the TAP bridge and `iperf3` to a sink on the host, through the network stack of the helper | At least 300 Mbit/s, and a median round trip time of less than 2 ms | Measures only the vsock path: 200 yamux pings and an upload of `-UploadMiB` MiB. The result is `partial` when the vsock path meets the targets. |
| S5 | Two virtio-blk disks (sparse raw files) with `serial=`, one of them read-only | The guest finds both disks by their serial numbers. | Reads the serial number and the read-only flag of each disk from the report of the init. |
| S6 | Workspace share: `git status` in a repository of 50,000 files, chmod +x that stays (`metadata`), case, and a rename over an open file | Record the behaviour. | Checks that the host sees a file that the guest writes. Does chmod 0755 in VM `a` and reads the mode in VM `b`. Tests case and a rename over an open file. Walks a tree of `-TreeFiles` files with `lstat`. |
| S7 | Jail: the helper and `openvmm.exe` under (a) a restricted token and a job object, (b) an AppContainer with no capabilities. Does `WHvCreatePartition` work? Can the jailed process read the credentials of the user? | (a) must pass. | Boots VM `jail-r` and VM `jail-ac`. Adds a probe credential. Runs `cmdkey /list:sandpit-spike-probe` in each jail, and in a normal process as a control. Records whether each process sees the probe credential. |
| S8 | `dockerd` in the guest (cgroup v2, netfilter) | `docker run hello-world` works from a local image. | Nothing. The result is `manual`. |
| S9 | S1 to S5 on Windows 11 Arm64 with `Image` and `--device-tree` | Record the behaviour. | On Arm64, it uses the results of S1, S2, S3 and S5. On x64, the result is `skipped`. |
| S10 | Start time and host memory of one VM | Record the values. | Records the time from the start of `openvmm.exe` to the hello answer, for VM `a` and VM `b`. Records the memory of `openvmm.exe`. |

For S7 (b), the script makes the AppContainer profile `Sandpit.Spike`. It
gives the AppContainer access to the run folder, the kernel and
`openvmm.exe` with `icacls`. At the end, it removes the access, the profile
and the probe credential. The probe credential is a random value, not a
real secret.

## Results of a check

| Result | Meaning |
| --- | --- |
| `pass` | The check passed. |
| `fail` | The check failed. Read the fallback rule. |
| `partial` | A part of the check passed. A later run must do the rest. |
| `manual` | A person must do the check. See "Checks to do by hand". |
| `skipped` | The check cannot run on this host. |
| `error` | The script could not do the check. Read the logs. |

## Files of a run

The script makes a new folder for each run in `-OutDir`. The default is
`%LOCALAPPDATA%\sandpit-spike`. The run folder holds these files:

| File | Contents |
| --- | --- |
| `spike.json` | The host, the inputs with their SHA-256 values, the result of each check and the data of each VM |
| `openvmm-version.txt` | The output of `openvmm.exe --version` |
| `sandpit-init` | The test init, when the script builds it |
| `cmdkey-<mode>.log` | The output of `cmdkey /list:sandpit-spike-probe` for check S7. `<mode>` is `plain` (the control), `restricted` or `appcontainer`. |
| `share\` | The workspace share of all VMs, with the tree of S6 |
| `<VM>\console.log` | The guest console of the VM |
| `<VM>\openvmm.log` | The output of `openvmm.exe`. The script sets `OPENVMM_LOG=info` when you do not set it. |
| `<VM>\boot\` | The root file system of the VM |
| `<VM>\base.img`, `<VM>\disk.img` | The disks of the VM |

When a check fails, read `console.log` first, then `openvmm.log`. For each
VM, `spike.json` also has the exit code of `openvmm.exe` and the last lines
of its log.

## Checks to do by hand

The test init cannot do all checks. Do these checks when the OpenVMM
backend of Sandpit boots a real sandbox.

In these steps, `<sandbox>` is the name of the sandbox, for example
`shell-my-app`.

### S4: network throughput

1. Start an `iperf3` server on the host:

   ```console
   $ iperf3 -s -p 5201
   ```

2. Let the sandbox connect to the port of the server:

   ```console
   $ sandpit policy allow network host.sandpit.internal:5201 --sandbox <sandbox>
   ```

3. Install `iperf3` in the sandbox. The base template does not have it.
4. Measure the throughput from the sandbox:

   ```console
   $ sandpit exec <sandbox> -- iperf3 -c host.sandpit.internal -p 5201 -t 30
   ```

5. Measure the median round trip time from the sandbox to the gateway.
6. Record the throughput and the median round trip time.

The check passes at 300 Mbit/s or more and a median of less than 2 ms.

### S6: git status

1. Clone a repository of about 50,000 files into the workspace folder.
2. Run `git status` in the sandbox two times:

   ```console
   $ sandpit exec <sandbox> -- git status
   ```

3. Record the time of the second run.
4. Run `git status` on the host and record its time.

### S8: Docker Engine in the guest

1. On a computer with Docker, save the `hello-world` image to a file:

   ```console
   $ docker save hello-world -o hello-world.tar
   ```

2. Copy `hello-world.tar` into the workspace folder.
3. Create a sandbox of the agent `shell` for the workspace folder. This
   agent uses the base template, which has Docker Engine.
4. Load the image in the sandbox:

   ```console
   $ sandpit exec <sandbox> -- docker load -i hello-world.tar
   ```

5. Run the image in the sandbox:

   ```console
   $ sandpit exec <sandbox> -- docker run hello-world
   ```

6. Record the result.

## Fallback rule

Use this table when a check fails. Record the decision in the section
"Results". The design of the backend follows the decision.

| Result | Decision |
| --- | --- |
| S2 or S6 fails because virtio-fs does not work | Boot from an initrd. Use `--virtio-9p` for the shares. |
| S3 fails because virtio-vsock does not work | Use `--hv --vmbus-vsock-path`. The guest kernel then needs `CONFIG_HYPERV` and `CONFIG_HYPERV_VSOCKETS`. |
| S4 is too slow | Add a `stream:` network endpoint to OpenVMM. It sends the frames over a Unix socket, as `-netdev stream` of QEMU does. Sandpit already builds `openvmm.exe` from source. Offer the change upstream. |
| S1 or S3 fails and has no fix, or OpenVMM crashes | Use WSL 2 with gVisor. See below. |
| S7 (a) fails | The OpenVMM backend cannot ship. Keep the Windows release jobs off. |
| S7 (b) passes, the control sees the probe credential and the AppContainer does not see it | `microvm.windows_appcontainer` can be turned on. |
| S7 (b) fails | Keep `microvm.windows_appcontainer` off. The restricted token and the job object stay the jail. |
| S9 fails on Arm64 with `--device-tree` | Run the script again with `-Acpi`. If one mode works, the helper uses it on Arm64. If no mode works, Windows on Arm64 has no microVM backend. |

### WSL 2 with gVisor

The first fallback is WSL 2 with gVisor:

- It works on the Home edition of Windows.
- It needs no administrator rights after WSL is installed.
- A Linux `sandpitd` with the gVisor backend runs in a WSL distribution
  with the name `sandpit`.
- The Windows `sandpitd.exe` relays its named pipe to that daemon with
  `wsl.exe -d sandpit -- sandpit system dial-stdio`.
- The workspaces show at `/mnt/c/...` in the distribution.
- The isolation is weaker, because all sandboxes share one VM. The CLI
  marks the backend as limited.

The Host Compute Service (HCS) is the second fallback. It needs the Pro
edition and administrator rights, so it comes after WSL 2.

Sandpit documents these fallbacks, but does not build them. Build one only
when the rule above selects it.

## Results

Copy the values from `spike.json` into this section after each run. Add a
new section for each host.

### Host

| Item | Value |
| --- | --- |
| Date of the run | not run |
| Windows version and build | not run |
| Edition | not run |
| Architecture | not run |
| CPU | not run |
| Memory | not run |
| PowerShell version | not run |
| OpenVMM commit and `--version` | not run |
| SHA-256 of `openvmm.exe` | not run |
| Kernel version and SHA-256 | not run |
| SHA-256 of the test init | not run |

### Checks

| Id | Result | Notes |
| --- | --- | --- |
| S1 | not run | |
| S2 | not run | |
| S3 | not run | |
| S4 | not run | |
| S5 | not run | |
| S6 | not run | |
| S7 (a) | not run | |
| S7 (b) | not run | |
| S8 | not run | |
| S9 | not run | |
| S10 | not run | |

### Decision

Not decided. The spike has not run yet.
