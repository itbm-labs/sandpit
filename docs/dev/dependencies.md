# Tools and dependencies

This page is for contributors. It lists the tools that each task needs. It
also gives the rules for the dependencies of the code: when to add one,
where its version is, and when to change `NOTICE`.

## Tools for each task

To build Sandpit and to run the unit tests, you need only the first items
of this list: Go, GNU make, Git and a C compiler.

- Linux on x86-64 or Arm64. To build and test the macOS backend (vz), use
  a Mac with macOS 13 or later and the Xcode Command Line Tools. The Mac
  can have Apple silicon or an Intel processor. See [Develop on macOS](macos.md).
- Go. The `go` and `toolchain` lines of `go.mod` give the version. With
  `GOTOOLCHAIN=auto` (the default), Go downloads the correct toolchain.
- GNU make and Git.
- A C compiler and the headers of the C library, because `sandpit-vmm` is a
  cgo build. The race detector of `make test` also needs cgo. Install
  `build-essential` on Debian and Ubuntu, or `gcc` and `glibc-devel` on
  Fedora.
- `readelf` (GNU binutils) for `make check-static` and `make check-glibc`.
- For an Arm64 build on an x86-64 host: the C cross compiler
  `aarch64-linux-gnu-gcc` (packages `gcc-aarch64-linux-gnu` and
  `libc6-dev-arm64-cross` on Debian and Ubuntu).
- For the guest artefacts of the microVM backends (libkrun, the guest
  kernel and `mke2fs`): Rust, Clang and the kernel build tools. See
  [packaging/guest/README.md](../../packaging/guest/README.md).
- For the end-to-end tests: gVisor `runsc`, the `newuidmap` and `newgidmap`
  helpers (package `uidmap` on Debian and Ubuntu, `shadow-utils` on Fedora),
  and subordinate IDs for your user in `/etc/subuid` and `/etc/subgid`. See
  [docs/install.md](../install.md).
- For the end-to-end tests over SSH (remote daemons, the move of a sandbox
  and the SDKs): the OpenSSH client and server (packages `openssh-client`
  and `openssh-server` on Debian and Ubuntu). For
  `TestCredentialHelperAWS`: moto and the AWS CLI, for example in a Python
  virtual environment with `pip install 'moto[server]' awscli`.
- For the SDKs in `sdk/`: Node.js 20.18.1 or later with npm, and Python
  3.11 or later with the `venv` module. See
  [docs/sdks.md](../sdks.md#test-the-sdks).
- For the documentation site (`make docs-site`): Python 3.11 or later with the
  `venv` module. The first run needs network access to PyPI.
- For the desktop app (the Go module in `desktop/`): Node.js 22 (22.22.2
  or later) with npm, and the development packages of GTK 4 and WebKitGTK
  6.0. On Debian and Ubuntu 24.04 or later, install `libgtk-4-dev` and
  `libwebkitgtk-6.0-dev`. See
  [Build the desktop app](building.md#build-the-desktop-app).
- For the end-to-end tests of the desktop app: Xvfb, `xauth`,
  `dbus-daemon`, `xdotool` and `xclip` (packages `xvfb`, `xauth`, `dbus`,
  `xdotool` and `xclip` on Debian and Ubuntu).
- For the Linux packages of the desktop app: GNU tar. To make the PNG icons
  again after a change of `packaging/desktop/icons/sandpit.svg`:
  `rsvg-convert` (package `librsvg2-bin`) and
  `packaging/desktop/render-icons.sh`.
- To boot the openvmm backend: Windows 11 or Windows Server 2025 with the
  Windows Hypervisor Platform. To build `openvmm.exe` with
  `packaging/windows/build-openvmm.ps1`: PowerShell 7.2 or later, rustup,
  and the Visual Studio C++ build tools with the Windows SDK. See
  [Develop for Windows](windows.md).
- `make generate-proto`, `make staticcheck`, `make actionlint`,
  `make kit-tck` and `make kit-tck-validate` need no other tool. They build
  buf, staticcheck, actionlint and kit-tck at a pinned version with the go
  command. The first run needs network access.
- `make vulncheck` builds govulncheck in the same way. Each run needs
  network access for the vulnerability database. The target also checks the
  desktop module, so it needs the development packages of the desktop app
  and `pkg-config`.

## Add or change a dependency

Each new dependency is code that runs on the computer of the user. Add one
only when it is really necessary, and tell the reason in the pull request.

1. Look for a solution with the Go standard library, or with a module that
   `go.mod` already has.
2. Make sure that the licence of the dependency permits its use in a
   program under the Apache License 2.0.
3. After a change of a Go import, run `go mod tidy` for both modules:

   ```console
   $ go mod tidy
   $ go -C desktop mod tidy
   ```

   The `lint` job of CI fails when one of them is not tidy. The desktop
   module uses packages of the root module, so a new dependency of the root
   module can also change `desktop/go.sum`.

4. Update `NOTICE` when one of these changes:
   - a module or an npm package of the desktop app,
   - a Go module that comes into a program and whose licence asks for a
     notice,
   - a runtime dependency of an SDK,
   - a macOS module that `sandpit-vmm` links.

## Where the versions are

Each version is pinned, so that a build gives the same result each time.

| Dependency | File |
| --- | --- |
| Go toolchain and Go modules | `go.mod` and `desktop/go.mod` |
| gVisor `runsc`, with the SHA-512 of its archives | `scripts/fetch-runsc.sh` |
| libkrun, libkrunfw, the guest kernel, e2fsprogs, Rust and OpenVMM, with their Git commits and SHA-256 values | `packaging/guest/VERSIONS` |
| The tools buf, staticcheck, govulncheck, actionlint, nfpm and kit-tck | `Makefile` (`BUF_VERSION`, `STATICCHECK_VERSION`, `GOVULNCHECK_VERSION`, `ACTIONLINT_VERSION`, `NFPM_VERSION`, `KIT_TCK_VERSION`) |
| The agents and the tools of the templates | The `ARG` lines of the Dockerfiles in `templates/` |
| npm packages | `package-lock.json` in `desktop/frontend` and in `sdk/typescript` |
| The development tools of the Python SDK | `sdk/python/requirements-dev.txt` |
| The generator of the documentation site | `website/requirements.txt` |
| GitHub Actions, by full commit SHA | `.github/workflows` |

`.github/dependabot.yml` lists the dependencies for which Dependabot opens
a pull request each week. When you add a folder with a package file, for
example a `go.mod`, a `package-lock.json` or a Dockerfile with a pinned
base image, add an entry for the folder. `TestDependabotFolders` in
`test/repofiles` fails when an entry is missing.

Before you send a change of a dependency, run `make vulncheck`. It tells
you when the code can call a function with a known vulnerability. CI runs
it for each change of the code and each week. Without the development
packages of the desktop app, the target checks the root module, and then it
fails in `desktop/`.
