# Roadmap

This page lists the work that comes next, in order. It has no dates and it
is not a promise. The order can change when users need something else more.

To give your opinion on an item, open or support an
[issue](https://github.com/itbm-labs/sandpit/issues). To work on an item,
read [CONTRIBUTING.md](CONTRIBUTING.md), and write in the issue first.

## Now

- **The first release** for Linux on x86-64 and Arm64, with `.deb` and
  `.rpm` packages and tarballs.
- **macOS packages.** The vz backend is in the code. The packages follow
  when the end-to-end tests pass on a Mac.
- **Tests that pass each time.** Some tests depend on time and fail on a
  busy CI computer.

## Next

- **Package sources:** apt and dnf repositories, an AUR package and a Homebrew
  tap, so that the package manager finds new versions. The release workflow can
  make them. They are off until the project has the keys and the accounts.
- **The desktop app** in the release files.
- **The SDKs** on npm and PyPI.
- **Arm64 tests** that boot a libkrun microVM. Today, CI only builds the
  Arm64 files.
- **Published benchmarks** for microVMs, next to the results for gVisor.
- **Review mode for a stopped microVM.** Today, you must start the sandbox
  before `sandpit diff` and `sandpit apply`.
- **CPU and memory use** of a sandbox on macOS and Windows.

## Later

- **Windows packages.** The openvmm backend is in the code. It needs tests
  on real Windows hosts first.
- **A desktop app for a remote daemon.** Today, the app connects only to
  the daemon on its own computer.
- **Signature checks** when Sandpit pulls a template or a kit.
- **More kit capabilities:** `usb-device@1` and `kvm@1`.
- **Driver plug-ins** for other microVM monitors.
- **A move of kit volumes and MCP definitions** with `sandpit move`.
- **Upstream proxies with SOCKS**, for company networks.
- **An external security audit** before version 1.0.

## What stays the same

Sandpit runs on your own computers. It needs no account and no sign-in, and
it sends no telemetry.
