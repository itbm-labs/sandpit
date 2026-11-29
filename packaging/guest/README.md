# Guest artefacts

This folder has the scripts that build the guest artefacts of the microVM
backends. The artefacts are libkrun, libkrunfw with the Sandpit guest
kernel, the kernel for Virtualization.framework, and a static `mke2fs`.
The workflow `.github/workflows/guest.yml` runs the same scripts in CI.

## Files

| File | Use |
| --- | --- |
| `VERSIONS` | The pinned versions, Git commits and SHA-256 values of the sources. |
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
| `Image` | `build-kernel.sh` | arm64 only. The uncompressed kernel for Virtualization.framework on macOS. |
| `vmlinux` | `build-kernel.sh` | amd64 only. The uncompressed kernel. |
| `kernel.config` | `build-kernel.sh` | The final kernel configuration. |
| `check-config.txt` | `build-kernel.sh` | The report of the Moby `contrib/check-config.sh`. |
| `mke2fs` | `build-e2fsprogs.sh` | The static `mke2fs` for the guest tools. |
| `SHA256SUMS` | all three | The SHA-256 of each file in the folder. |

## Build the artefacts

1. Install the build tools. On Debian and Ubuntu:

   ```console
   $ sudo apt-get install bc bison build-essential clang curl flex libclang-dev libelf-dev libssl-dev musl-tools python3 python3-pyelftools xz-utils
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
Linux 6.12.115 with the libkrunfw patches. `build-kernel.sh` does these
steps:

1. It copies `config-libkrunfw_<arch>` of libkrunfw to `.config`.
2. It merges `sandpit.config` over it and runs `make olddefconfig`.
3. It stops if an option of `sandpit.config` does not have its value in
   the result.
4. It runs the Moby `contrib/check-config.sh` on the result. It stops if
   an option in the "Generally Necessary" list is missing.

The exit code of `check-config.sh` also covers the build host, for
example the cgroup mounts and AppArmor. `build-kernel.sh` does not use
that exit code, because the guest kernel does not run on the build host.

The kernel has no loadable modules, so each option is built in. A line in
`sandpit.config` that starts with `#arm64 ` or `#amd64 ` applies only to
that architecture.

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

## Licences

libkrun uses the Apache License 2.0. The guest kernel uses GPL-2.0, and
the libkrunfw library code uses LGPL-2.1. e2fsprogs uses GPL-2.0. A
release that contains these files must also publish their source: the
archives in the download folder, `sandpit.config` and `kernel.config`.
`build-source.sh` writes this archive.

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
