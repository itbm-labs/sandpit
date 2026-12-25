# Guest artefacts

This folder has the scripts that build the guest artefacts of the microVM
backends. The artefacts are libkrun, libkrunfw with the Sandpit guest
kernel, the uncompressed kernel for Virtualization.framework and OpenVMM,
and a static `mke2fs`. The workflow `.github/workflows/guest.yml` runs the
same scripts in CI.

`VERSIONS` also pins OpenVMM and `protoc` for `openvmm.exe`, the virtual
machine monitor of the openvmm backend on Windows. The script
`packaging/windows/build-openvmm.ps1` builds it. See
[openvmm.exe for Windows](#openvmmexe-for-windows).

## Files

| File | Use |
| --- | --- |
| `VERSIONS` | The pinned versions, Git commits and SHA-256 values of the sources, also of OpenVMM and `protoc` for Windows. |
| `sandpit.config` | The kernel configuration fragment of Sandpit. The kernel script merges it over the libkrunfw configuration. |
| `build-kernel.sh` | Builds the guest kernel and `libkrunfw.so.5` from one kernel source tree. |
| `build-libkrun.sh` | Builds `libkrun.so.1`. |
| `build-e2fsprogs.sh` | Builds a static `mke2fs` with musl. |
| `build-source.sh` | Writes the source archive of the GPL and LGPL parts for a release. See [The source archive](#the-source-archive). |
| `common.sh` | Shell functions that all the scripts in this folder share. |

## Outputs

`build-kernel.sh`, `build-libkrun.sh` and `build-e2fsprogs.sh` build for
the architecture of the host (amd64 or arm64). These scripts can write to
the same output folder:

| File | Script | Use |
| --- | --- | --- |
| `libkrun.so.1` | `build-libkrun.sh` | The virtual machine monitor library for `sandpit-vmm` on Linux. |
| `libkrun.h` | `build-libkrun.sh` | The C header of the same libkrun version. |
| `libkrunfw.so.5` | `build-kernel.sh` | The guest kernel for libkrun on Linux. |
| `Image` | `build-kernel.sh` | arm64 only. The uncompressed kernel for Virtualization.framework on Macs with Apple silicon and for OpenVMM on Windows. |
| `bzImage` | `build-kernel.sh` | amd64 only. The same kernel as `vmlinux` in the bzImage format, for Virtualization.framework on Intel Macs. |
| `vmlinux` | `build-kernel.sh` | amd64 only. The uncompressed kernel for OpenVMM on Windows. |
| `kernel.config` | `build-kernel.sh` | The final kernel configuration. |
| `check-config.txt` | `build-kernel.sh` | The report of the Moby `contrib/check-config.sh`. |
| `mke2fs` | `build-e2fsprogs.sh` | The static `mke2fs` for the guest tools. |
| `SHA256SUMS` | all three | The SHA-256 of each file in the folder. |

## Build the artefacts

1. Install the build tools. On Debian and Ubuntu:

   ```console
   $ sudo apt-get install bc bison build-essential clang curl flex libclang-dev libelf-dev libssl-dev musl-tools patch python3 python3-pyelftools xz-utils
   ```

2. Install Rust with `cargo`. CI uses the `RUST_VERSION` of `VERSIONS`.

3. Make sure that `libclang.so` is in a standard folder. The package
   `libclang-dev` puts it there. If it is in another folder, set
   `LIBCLANG_PATH` to that folder.

4. Make sure that `python3` can import `elftools`. The package
   `python3-pyelftools` gives it to the `python3` of the system.

5. Build the kernel and libkrunfw:

   ```console
   $ packaging/guest/build-kernel.sh -j 4 out/amd64
   ```

6. Build libkrun:

   ```console
   $ packaging/guest/build-libkrun.sh -j 4 out/amd64
   ```

7. Build `mke2fs`:

   ```console
   $ packaging/guest/build-e2fsprogs.sh -j 4 out/amd64
   ```

The scripts keep the source archives in `/tmp/sandpit-guest/downloads`.
Use `-w DIR` to change the build folder, and `-d DIR` to change the
download folder. A second run uses the archives again.

With 2 jobs, the kernel build takes about 20 minutes. libkrun and
`mke2fs` take a few minutes. To make and check only the kernel
configuration, run `build-kernel.sh -k`. This step takes about one
minute.

## How the scripts check the sources

Each source archive must have the SHA-256 of `VERSIONS`. The scripts
download the GitHub tag archives from `github.com`. When a proxy blocks
that download, the scripts get the tag with Git, check the commit, and
make the same archive with `git archive` and `gzip -n`. GitHub makes its
archives in the same way, so the SHA-256 is the same. To stop the Git
fallback, set `GUEST_GIT_FALLBACK=0`.

## The kernel configuration

The kernel source is the `libkrun/linux` tag that libkrunfw names:
Linux 6.12.115 with the libkrunfw patches. `build-kernel.sh` applies the
patches in `packaging/guest/patches`. Then it does these steps:

1. Before it downloads the sources, it checks that `sandpit.config` has
   the pinned lines for all architectures. See below.
2. It copies `config-libkrunfw_<arch>` of libkrunfw to `.config`.
3. It merges `sandpit.config` over it and runs `make olddefconfig`.
4. It stops if an option of `sandpit.config` does not have its value in
   the result.
5. It runs the Moby `contrib/check-config.sh` on the result. It stops if
   an option in the "Generally Necessary" list is missing.

The exit code of `check-config.sh` also covers the build host, for
example the cgroup mounts and AppArmor. `build-kernel.sh` does not use
that exit code, because the guest kernel does not run on the build host.

The kernel has no loadable modules, so each option is built in. A line in
`sandpit.config` that starts with `#arm64 ` or `#amd64 ` applies only to
that architecture.

Other Sandpit code needs some options. `build-kernel.sh` calls them the
pinned lines. `sandpit.config` must have each pinned line with no `#arm64 `
or `#amd64 ` prefix, and the script stops when a line is missing:

| Line | Why Sandpit needs it |
| --- | --- |
| `CONFIG_TUN=y` | `sandpit-init` makes a TAP device for the network over vsock of OpenVMM on Windows. |
| `# CONFIG_OVERLAY_FS_REDIRECT_DIR is not set` | The overlay writes no redirect entries in an upper layer by default. |
| `# CONFIG_OVERLAY_FS_METACOPY is not set` | The overlay writes no metacopy entries in an upper layer by default. |

Review mode and `sandpit template save` read the upper layer of an
overlay. They need entries that hold all of their data. Do not remove a
pinned line. To add one, change the `PINNED` list in `build-kernel.sh` and
`sandpit.config` together.

## The kernel patches

| Patch | Why Sandpit needs it |
| --- | --- |
| `0001-virtiofs-add-uid-and-gid-mount-options.patch` | The virtio-fs server of macOS reports the user of the process that asks as the owner of a file. With the options, all files of a share belong to the agent user. |

A patch must apply with no fuzz. When you change the kernel version, make
the patches again. The source archive of a release has the patches.

## Change a version

1. Change the version, the tag and the commit in `VERSIONS`.
2. Download the new archive and calculate its SHA-256:

   ```console
   $ curl -fsSL https://github.com/libkrun/libkrunfw/archive/refs/tags/v5.6.4.tar.gz | sha256sum
   ```

3. Put the SHA-256 in `VERSIONS`.
4. Run the scripts.

For libkrunfw, also change the kernel tag and commit. The libkrunfw
Makefile gives the kernel tag. `build-kernel.sh` stops if `VERSIONS` and
the Makefile do not agree.

When a proxy blocks the archive download, make the archive with Git, as
the scripts do. For example, for OpenVMM:

```console
$ git init -q /tmp/openvmm && cd /tmp/openvmm
$ git fetch -q --depth 1 https://github.com/microsoft/openvmm refs/tags/openvmm-v0.5.0
$ git rev-parse FETCH_HEAD
$ git -c core.autocrlf=false -c core.eol=lf -c tar.umask=0002 archive --format=tar --prefix=openvmm-openvmm-v0.5.0/ FETCH_HEAD | gzip -cn | sha256sum
```

The second command gives the commit for `OPENVMM_COMMIT`. The prefix is
the top folder of the GitHub archive: the name of the repository, a
hyphen, and the tag. GitHub removes a `v` at the start of the tag, for
example `libkrun-1.19.8` for the tag `v1.19.8`.

## openvmm.exe for Windows

The openvmm backend runs each sandbox in `openvmm.exe` on the Windows
Hypervisor Platform. Sandpit builds `openvmm.exe` from the source of the
tag that `VERSIONS` pins, so that each release can name its source. The
`openvmm` job of `.github/workflows/release.yml` runs the script for x64
and Arm64 on a Windows runner.

`packaging/windows/build-openvmm.ps1` does these steps:

1. It downloads the OpenVMM tag archive and `protoc`, and checks their
   SHA-256 against `OPENVMM_SHA256` and `PROTOC_WIN64_SHA256`.
2. It installs the Rust toolchain `RUST_VERSION` with `rustup`.
3. It downloads the crates of the OpenVMM `Cargo.lock` file with
   `cargo fetch --locked`. Cargo checks the SHA-256 of each crate.
4. It builds the `openvmm` package with `--locked` and `--offline`. It
   turns off the default features and gives only `OPENVMM_FEATURES`.
5. It collects the licence files of the crates in `openvmm.exe`.

With only the `virt_whp` feature, `openvmm.exe` has no NAT network
backend. Sandpit never gives OpenVMM a network device: the guest network
goes over vsock to the gateway of the daemon.

The script needs Windows 10 or 11, PowerShell 7.2 or later, `rustup`, and
the Visual Studio C++ build tools with the Windows SDK. For Arm64, it also
needs the MSVC Arm64 build tools. Run it in PowerShell:

```console
PS> pwsh -File packaging\windows\build-openvmm.ps1 -Arch amd64 -OutDir C:\out\openvmm-amd64
```

The output folder has these files:

| File | Contents |
| --- | --- |
| `openvmm.exe` | The virtual machine monitor. The script does not sign it. |
| `openvmm-LICENSE.txt` | The MIT licence of OpenVMM. |
| `openvmm-third-party.txt` | The licence files of the Rust crates in `openvmm.exe`. |
| `openvmm-version.txt` | The version, the commit, the target and the features. |
| `SHA256SUMS` | The SHA-256 of each file. |

When the host cannot download from `github.com`, give the archives with
`-Archive` and `-ProtocArchive`. The script still checks their SHA-256.

Before you change the OpenVMM version, make sure that the arguments of
`internal/vmm/openvmm/args.go` still work with the new version. Use a tag
that is at least two weeks old.

## Licences

libkrun uses the Apache License 2.0. The guest kernel uses GPL-2.0, and
the libkrunfw library code uses LGPL-2.1. e2fsprogs uses GPL-2.0. A
release that contains these files must also publish their source: the
archives in the download folder, `sandpit.config` and `kernel.config`.
`build-source.sh` writes this archive.

OpenVMM uses the MIT licence, and its crates use permissive licences. The
Windows installer has `openvmm-LICENSE.txt` and `openvmm-third-party.txt`.
`protoc` (BSD-3-Clause) is only a build tool. The release does not contain
it.

## The source archive

The release workflow (`.github/workflows/release.yml`) runs
`build-source.sh`, and the release publishes the result as
`sandpit-guest-src_<version>.tar`. The script needs bash, curl, GNU tar,
gzip and sha256sum. It also needs Git when a proxy blocks the downloads
from `github.com`.

1. Build the artefacts of each architecture of the release. Keep the
   `kernel.config` of each architecture.

2. Write the archive. Give `-c ARCH=FILE` one time for each architecture:

   ```console
   $ packaging/guest/build-source.sh -c amd64=out/amd64/kernel.config -c arm64=out/arm64/kernel.config out/sandpit-guest-src.tar
   ```

The archive is a tar file with no compression. It has one folder,
`sandpit-guest-src`, with these files:

| File | Contents |
| --- | --- |
| `linux-<tag>.tar.gz` | The kernel source of libkrunfw: Linux with the libkrunfw patches (GPL-2.0). |
| `libkrunfw-<version>.tar.gz` | libkrunfw: the library code (LGPL-2.1) and the kernel patches (GPL-2.0). |
| `e2fsprogs-<version>.tar.xz` | The source of `mke2fs` (GPL-2.0, with libraries under LGPL-2.0, BSD-3-Clause and MIT). |
| `kernel-<arch>.config` | The final kernel configuration of each architecture. |
| `packaging/guest/` | `VERSIONS`, `sandpit.config`, this README and the build scripts. |
| `README` | How to build the files again. |
| `SHA256SUMS` | The SHA-256 of each file. |

The script uses the download folder of the build scripts. `-d DIR`
changes it. An archive in that folder with the pinned SHA-256 is used
again. The same inputs give the same tar file: the file times are
`SOURCE_DATE_EPOCH`, or 0 when it is not set.
