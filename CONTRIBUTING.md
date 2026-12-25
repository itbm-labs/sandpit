# Contributing to Sandpit

This page tells you how to build and test Sandpit, and which rules apply to
code, documentation and commits. Read it before you send a pull request.

Sandpit uses the Apache License 2.0. You keep the copyright of your work.
The project asks for no copyright assignment and no contributor licence
agreement. Each commit must have a sign-off under the Developer Certificate
of Origin (see [Sign your commits](#sign-your-commits)).

To report a security vulnerability, do not open an issue or a pull request.
Follow [SECURITY.md](SECURITY.md).

## Requirements

- Linux on x86-64 or Arm64. To build and test the macOS backend (vz), use
  a Mac with macOS 13 or later and the Xcode Command Line Tools. The Mac
  can have Apple silicon or an Intel processor. See
  [Build on macOS](#build-on-macos).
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
  [packaging/guest/README.md](packaging/guest/README.md).
- For the end-to-end tests: gVisor `runsc`, the `newuidmap` and `newgidmap`
  helpers (package `uidmap` on Debian and Ubuntu, `shadow-utils` on Fedora),
  and subordinate IDs for your user in `/etc/subuid` and `/etc/subgid`. See
  [docs/install.md](docs/install.md).
- For the end-to-end tests over SSH (remote daemons, the move of a sandbox
  and the SDKs): the OpenSSH client and server (packages `openssh-client`
  and `openssh-server` on Debian and Ubuntu). For
  `TestCredentialHelperAWS`: moto and the AWS CLI, for example in a Python
  virtual environment with `pip install 'moto[server]' awscli`.
- For the SDKs in `sdk/`: Node.js 20.18.1 or later with npm, and Python
  3.11 or later with the `venv` module. See
  [docs/sdks.md](docs/sdks.md#test-the-sdks).
- For the desktop app (the Go module in `desktop/`): Node.js 22 (22.22.2
  or later) with npm, and the development packages of GTK 4 and WebKitGTK
  6.0. On Debian and Ubuntu 24.04 or later, install `libgtk-4-dev` and
  `libwebkitgtk-6.0-dev`. See [Build the desktop app](#build-the-desktop-app).
- For the end-to-end tests of the desktop app: Xvfb, `xauth` and
  `dbus-daemon` (packages `xvfb`, `xauth` and `dbus` on Debian and
  Ubuntu).
- For the Linux packages of the desktop app: GNU tar. To make the PNG icons
  again after a change of `packaging/desktop/icons/sandpit.svg`:
  `rsvg-convert` (package `librsvg2-bin`) and
  `packaging/desktop/render-icons.sh`.
- To boot the openvmm backend: Windows 11 or Windows Server 2025 with the
  Windows Hypervisor Platform. To build `openvmm.exe` with
  `packaging/windows/build-openvmm.ps1`: PowerShell 7.2 or later, rustup,
  and the Visual Studio C++ build tools with the Windows SDK. See
  [Check the Windows code](#check-the-windows-code).
- `make generate-proto`, `make actionlint`, `make kit-tck` and
  `make kit-tck-validate` need no other tool. They build buf, actionlint
  and kit-tck at a pinned version with the go command. The first run needs
  network access.

## Build

1. Clone the repository.
2. Run `make build`.

The command builds four binaries, the five built-in credential helpers and
the link `git-remote-sandpit` into `bin/`:

| Binary | Job | Build |
| --- | --- | --- |
| `sandpit` | The command-line tool. Git runs it as `git-remote-sandpit`, the remote helper of clone mode. | Static (`CGO_ENABLED=0`). |
| `sandpitd` | The daemon. | Static (`CGO_ENABLED=0`). |
| `sandpit-vmm` | The helper process of each sandbox. It loads libkrun for the libkrun backend. | cgo (`CGO_ENABLED=1`). It may need only the C library. |
| `sandpit-init` | The guest agent, PID 1 in each sandbox. | Static (`CGO_ENABLED=0`). It must be static. |
| `sandpit-credential-1password`, `sandpit-credential-vault`, `sandpit-credential-aws`, `sandpit-credential-gcp`, `sandpit-credential-azure` | The built-in credential helpers. The daemon runs a helper to get a secret from a password manager or a secret manager (see [Credential helpers](docs/credentials.md#credential-helpers)). The daemon finds them next to `sandpitd`. | Static (`CGO_ENABLED=0`). |

The build uses `-trimpath`. It sets the version from the latest Git tag with
`-ldflags -X` into `internal/version`. To set another version, run
`make build VERSION=1.2.3`. At the end, `make check-static` makes sure that
`sandpit`, `sandpitd`, `sandpit-init` and the credential helpers are static,
and that `sandpit-vmm` needs only the C library.

To build for Arm64 on an x86-64 host, give the cross compiler:

```console
$ make build GOARCH=arm64 CC=aarch64-linux-gnu-gcc
```

`sandpit-vmm` needs the glibc version of the build host, or a later version,
at run time. `make check-glibc` shows the glibc version that
`bin/sandpit-vmm` needs. It fails when this version is newer than
`GLIBC_MAX`. The default is 2.34, the glibc of RHEL 9. The release builds
`sandpit-vmm` in an Ubuntu 22.04 container, so that it runs on glibc 2.34
and later.

### Build on macOS

`make build` is for Linux. It builds `sandpit-init` for Linux on each
host, but it builds `sandpitd` with `CGO_ENABLED=0`. On macOS, such a
`sandpitd` has no FSEvents source for the file event replay. On a Mac,
build the programs with `go build`, as in
[Build the vz backend from source](docs/install.md#build-the-vz-backend-from-source):

- `sandpit` and the credential helpers with `CGO_ENABLED=0`.
- `sandpitd` and `sandpit-vmm` with `CGO_ENABLED=1`. `sandpit-vmm` needs
  cgo for Virtualization.framework, and `sandpitd` needs it for the
  FSEvents source of the file event replay.
- `sandpit-init` with `CGO_ENABLED=0 GOOS=linux`, because it runs in the
  Linux guest. Its architecture is the architecture of the Mac.

Then sign `sandpit-vmm` with the entitlement
`com.apple.security.virtualization` in `packaging/macos/vz.entitlements`.
An ad hoc signature is enough. Without the entitlement,
Virtualization.framework refuses each VM.

The release uses `packaging/macos/build-tarball.sh`. It builds the programs,
adds the guest files, signs the programs and makes the tarball. The lists of
the programs are in `packaging/macos/common.sh`. When you add a program, add
it to the lists of `common.sh`, `.goreleaser.yaml` and
`packaging/homebrew/sandpit.rb`. The tests in `packaging/macos` and
`packaging/homebrew` compare these lists. They run on Linux with `make test`.

`make e2e` and `make bench` also run `make build`. To run the end-to-end
tests on a Mac, give the folder of the programs in `SANDPIT_E2E_BIN`, and
run `go test` yourself:

```console
$ TMPDIR=/tmp SANDPIT_E2E_BIN=$PWD/out SANDPIT_E2E_BACKEND=vz go test -tags e2e -count=1 -timeout 140m ./test/e2e/...
```

`TMPDIR=/tmp` keeps the paths of the test sockets short: a Unix socket
path has at most 104 bytes on macOS. The helper of a sandbox keeps running
when its daemon stops, so stop the programs of a failed run yourself.

To check the macOS code on Linux, run `GOOS=darwin CGO_ENABLED=0 go vet
./...`. The cgo files of the vz helper and of the FSEvents source need a
Mac.

### Build the desktop app

The desktop app is the separate Go module in `desktop/`. It uses Wails
v3.1.0, and it needs cgo on Linux and macOS. The front end is a React
project in `desktop/frontend`. [docs/desktop.md](docs/desktop.md) tells
users how to install and use the app.

1. Build the front end into `desktop/frontend/dist`:

   ```console
   $ make desktop-frontend
   ```

2. Build the app into `bin/sandpit-desktop`:

   ```console
   $ make desktop
   ```

`make desktop-frontend` runs `npm ci --ignore-scripts`, so npm runs no
install script of a package. The app embeds the front end. An app without
the front end shows a page that tells you to build it. `GTK=3` builds the
app with GTK 3 and WebKit2GTK 4.1. `DESKTOP_UPDATE_KEY` puts the public
release key of the updater into the app. Without the key, the app never
looks for updates.

`make test` and `make vet` do not include the desktop module. Use
`make desktop-test` for its unit tests. `make fmt` and `make fuzz`
include the desktop module. After a change of a bound service or of an
event of package `app`, run `make desktop-bindings` and commit
`desktop/frontend/src/bindings`.

### Check the Windows code

The Windows programs build without cgo. A Linux host cannot run them, but
Go can check and build them.

1. Run `go vet` for Windows on amd64 and arm64:

   ```console
   $ make vet-windows
   ```

2. Build the Windows programs:

   ```console
   $ GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -o /tmp/sandpit-windows/ ./cmd/sandpit ./cmd/sandpitd ./cmd/sandpit-vmm
   ```

3. Check the desktop app for Windows:

   ```console
   $ GOOS=windows CGO_ENABLED=0 go -C desktop vet ./...
   ```

The unit tests of the Windows code run only on Windows. The `windows` job
of `ci.yml` runs them on x64 and Arm64 (see
[Continuous integration](#continuous-integration)). On a Windows
computer, run the commands of that job. Set `SANDPIT_TEST_KEYCHAIN=1` to
run `TestRealKeychain` and `TestRealKeychainChunks` against the real
Credential Manager.

The openvmm backend boots only on a Windows host with the Windows
Hypervisor Platform. The GitHub Windows runners do not have it.
`e2e-openvmm.yml` shows the steps of an end-to-end run on such a host:

1. Build `openvmm.exe` with `packaging/windows/build-openvmm.ps1`.
2. Build `sandpit.exe`, `sandpitd.exe` and `sandpit-vmm.exe` into a
   `bin` folder, and put `openvmm.exe` next to them.
3. Put `vmlinux` and `mke2fs` of the amd64 guest artefacts and a Linux
   build of `sandpit-init` into `lib\guest\amd64` next to the `bin`
   folder.
4. Run the tests with `SANDPIT_E2E_BIN` set to the `bin` folder and
   `SANDPIT_E2E_BACKEND=openvmm`.

Run the tests as a standard user. Keep the path of `%TEMP%` short,
because a socket path has at most 107 bytes.

### Other make targets

| Command | What it does |
| --- | --- |
| `make install` | Installs the binaries, the credential helpers, the `git-remote-sandpit` link and the systemd user unit. `PREFIX` (default `/usr/local`), `BINDIR`, `LIBDIR` (default `/usr/lib/sandpit`) and `DESTDIR` change the folders. Run `make build` first. |
| `make install GUEST_DIR=<dir>` | Also installs the guest artefacts of `GUEST_ARCH` from `<dir>/<arch>`: `libkrun.so.1` and `libkrunfw.so.5` in `LIBDIR`, and `mke2fs` in `LIBDIR/guest/<arch>`. `GUEST_ARCH` is `GOARCH`, else `go env GOARCH`, else the architecture of the host. |
| `make uninstall` | Removes the installed files. |
| `make check-static` | Checks the ELF headers of the binaries in `bin/` (see above). `make build` runs it. |
| `make check-glibc` | Checks the newest glibc version that `GLIBC_CHECK_FILES` (default `bin/sandpit-vmm`) need. `GLIBC_MAX=off` turns the check off. |
| `make guest-tree GUEST_DIR=<dir>` | Copies the guest artefacts of amd64 and arm64 to `bin/guest/<arch>/lib/sandpit` for GoReleaser. When an architecture folder has a `SHA256SUMS` file, the target checks the files against it. It also runs `make check-glibc` on the libraries. |
| `make docs` | Writes `docs/cli.md` from the commands of the CLI, and `docs/api-scopes.md` from the token scopes of the API. Run it after each change of the CLI or of a scope. `TestReference` in `internal/cli` and `TestScopeDoc` in `api` fail when a file is not current. |
| `make generate-proto` | Checks the protocol of the driver plug-ins (`pkg/driverplugin/proto`) with the lint rules and the format check of buf at `BUF_VERSION`. Then it generates the Go code into `pkg/driverplugin/internal/driverpb`. See [Generated code](#generated-code). |
| `make sdk-fake` | Builds `bin/sandpit-sdk-fake`, the fake daemon of the SDK tests (`test/sdkfake`), for this computer. |
| `make sdk-generate` | Generates the code of the TypeScript and Python SDKs from `api/openapi.yaml`. It runs `npm ci --ignore-scripts` when `node_modules` is older than `package-lock.json`. The Python tools go into the virtual environment `SDK_VENV` (default `.cache/sdk-venv`), which `PYTHON` (default `python3`) makes. `NPM` gives the npm command. |
| `make completions` | Writes the shell completion files to `bin/completions`. |
| `make vet-windows` | Runs `go vet` with `GOOS=windows` and `CGO_ENABLED=0` for each architecture of `WINDOWS_ARCHES` (amd64 and arm64). See [Check the Windows code](#check-the-windows-code). |
| `make actionlint` | Checks the files in `.github/workflows` with actionlint at `ACTIONLINT_VERSION`. When `shellcheck` is in `PATH`, actionlint also checks the `run` scripts. `ACTIONLINT_FLAGS` ignores the runner labels `ubuntu-26.04`, which this version does not know. |
| `make nfpm` | Runs nfpm at `NFPM_VERSION` with `NFPM_ARGS` (default `--version`). |
| `make desktop` | Builds the desktop app into `bin/sandpit-desktop`. `GTK=3` builds with GTK 3. `DESKTOP_UPDATE_KEY` is the public release key of the updater. See [Build the desktop app](#build-the-desktop-app). |
| `make desktop-frontend` | Builds the front end of the desktop app into `desktop/frontend/dist` with npm. |
| `make desktop-bindings` | Writes the TypeScript bindings of the bound services into `desktop/frontend/src/bindings` with the Wails command-line tool. CI fails when the committed files are not current. |
| `make desktop-check-release` | Checks that `DESKTOP_CHECK_FILE` (default `bin/sandpit-desktop`) is a release build: the tag `production`, the built front end, `-trimpath`, no test tag (`mcp`, `server`, `devtools`, `desktope2e`) and no race detector. With `DESKTOP_REQUIRE_UPDATE_KEY=1`, the app must have the key of `DESKTOP_UPDATE_KEY`. |
| `make desktop-deb` | Builds the app and its `.deb` package into `bin/desktop` with nfpm and `packaging/desktop/nfpm.yaml`. It runs `desktop-check-release` and checks that the app needs glibc `DESKTOP_GLIBC` (default 2.34) or earlier. Linux only. |
| `make desktop-rpm` | Builds the app and its `.rpm` package into `bin/desktop`, with the same checks. Linux only. |
| `make desktop-tarball` | Builds the app, its tarball and its update archive (`_update.tar.gz`, only the program) into `bin/desktop`, with the same checks. Linux only. It needs GNU tar. |
| `make clean` | Removes `bin/` and `dist/`. |

`make install` replaces each file in `LIBDIR` by rename. A running
sandbox maps `sandpit-init` and the libkrun libraries into memory, and a
write into the old file would stop it with `SIGBUS`.

## Test

| Command | What it does |
| --- | --- |
| `make test` | Runs all unit tests with the race detector. |
| `make test-short` | Runs the unit tests in short mode. Tests that need the network do not run. |
| `make fuzz` | Runs each fuzz target (`FuzzXxx`) for 10 seconds. Set `FUZZTIME=1m` for a longer run. |
| `make e2e` | Runs the end-to-end tests in `test/e2e` (build tag `e2e`). |
| `make bench` | Runs the benchmarks in `test/e2e` (build tags `e2e` and `bench`). See [Benchmarks](#benchmarks). |
| `make lint` | Checks the format with `gofmt` and runs `go vet`. It uses the `gofmt` of the Go toolchain of `go.mod`, which can be another version than the `gofmt` in `PATH`. Set `GOFMT` to use another program. |
| `make sdk-test` | Runs the unit tests of the TypeScript and Python SDKs against `bin/sandpit-sdk-fake`. It removes `SANDPIT_HOST`, `SANDPIT_TOKEN`, `SANDPIT_TLS_BUNDLE` and `SANDPIT_SSH_COMMAND` from the environment, so that no test reaches a real daemon. |
| `make sdk-check` | Runs `make sdk-generate`, and fails when the generated SDK code is not the same as in Git. Then it checks the SDK versions with `scripts/sdk-version.sh --check`, runs the linters and the type checks, and runs `make sdk-test`. |
| `make kit-tck` | Runs the runtime suite of the kit specification in `TestKitTCK`, against a daemon of the test harness. `KIT_TCK_VERSION` (default `v3.0.0-m.14`, the version in `go.mod`) is the version of the suite. `KIT_TCK_FLAGS` (default `-v -count=1 -timeout 10h`) go to `go test`. It needs `runsc` and the network, and it takes hours. See [The kit conformance suites](#the-kit-conformance-suites). |
| `make kit-tck-validate` | Builds the test kits and the example kits of the kit specification with `sandpit kit build`, and runs the validator suite on each one. |
| `make desktop-test` | Runs `go vet`, the unit tests with the race detector and each fuzz target of the desktop module for `DESKTOP_FUZZTIME` (default 5 seconds). |
| `make desktop-e2e` | Builds the desktop app and runs its end-to-end tests in `desktop/test/e2e` (build tag `desktope2e`) under Xvfb. See [End-to-end tests of the desktop app](#end-to-end-tests-of-the-desktop-app). |

The host can have few CPUs. To test one package, run Go directly:

```console
$ go test ./internal/policy/...
$ go test -run '^$' -fuzz '^FuzzParsePattern$' -fuzztime 30s ./internal/policy
```

### Unit tests with the real libkrun

The unit tests of `internal/vmm` and `internal/vmm/krun` use a fake libkrun
that they build with the C compiler. Some tests also use the real libraries
when you give them. Build the libraries with the scripts in
[packaging/guest](packaging/guest/README.md). These variables turn on the
tests:

| Variable | Use |
| --- | --- |
| `SANDPIT_TEST_LIBKRUN` | The path of a real `libkrun.so.1`. Set it together with `SANDPIT_TEST_LIBKRUNFW`. The tests load the libraries and configure a VM. On a host with no `/dev/kvm`, they also check that the helper stops with a clear error. |
| `SANDPIT_TEST_LIBKRUNFW` | The path of a real `libkrunfw.so.5`, the guest kernel. Set it together with `SANDPIT_TEST_LIBKRUN`. |
| `SANDPIT_TEST_KVM_SMOKE` | Set it to `1` to run `TestKVMSmoke`. The test boots the guest kernel in the libkrun helper with a test init. It needs `/dev/kvm` and the two variables above. The `kvm-smoke` job of `.github/workflows/guest.yml` runs it. |
| `SANDPIT_TEST_KVM_SECCOMP_LOG` | Set it to `1` to run `TestKVMSmoke` with the seccomp log mode of the helper. The kernel then logs each system call that the filter would refuse, and the call does not fail. |
| `SANDPIT_TEST_MKE2FS` | A static `mke2fs` for the stage 0 test of the guest agent (`internal/guest/agent`). The default is `/usr/lib/sandpit/guest/<arch>/mke2fs`, then the `mke2fs` of the host. |

For example, with the artefacts of `packaging/guest` in `out/amd64`:

```console
$ export SANDPIT_TEST_LIBKRUN=$PWD/out/amd64/libkrun.so.1
$ export SANDPIT_TEST_LIBKRUNFW=$PWD/out/amd64/libkrunfw.so.5
$ SANDPIT_TEST_KVM_SMOKE=1 go test -count=1 -run '^TestKVMSmoke$' ./internal/vmm
```

### End-to-end tests

The end-to-end tests start real sandboxes. They use the gVisor backend
unless you set `SANDPIT_E2E_BACKEND`. They need network access.

1. Download the pinned gVisor release:

   ```console
   $ scripts/fetch-runsc.sh -a host /tmp/gvisor
   ```

2. Tell the tests where `runsc` is:

   ```console
   $ export SANDPIT_E2E_RUNSC=/tmp/gvisor/amd64/runsc
   ```

3. Run the tests:

   ```console
   $ make e2e
   ```

`make e2e` builds the binaries into `bin/` first. Each test starts its own
daemon, or uses a daemon that the tests share. Each daemon has its own
folders, so the tests do not touch your sandboxes. When a test fails, the
test log shows the daemon log.

The network, credential, agent and approval tests do not send requests to
public servers or to a real API. `test/e2e/fakenet_test.go` starts local
servers for the hosts that they need (`example.com`, `api.anthropic.com`,
`api.github.com`, `bedrock-runtime.us-east-1.amazonaws.com` and others), with
a test CA, and a local proxy that the test daemon gets as
`network.upstream_proxy`. The servers send back the request that they got,
so that a test can see the headers that the gateway sent. The servers also
record each request: the headers, the query, the size and SHA-256 of the
body, and its first 64 KiB. The host must still resolve these names, because
the gateway checks the address of each name before it sends the name to the
proxy.

Some tests check one backend only, for example the jail of the gVisor
helper. These tests skip when the run uses another backend.

These variables change the end-to-end tests:

| Variable | Use |
| --- | --- |
| `SANDPIT_E2E_BACKEND` | The backend of the test sandboxes: `gvisor` (the default), `libkrun`, `vz` or `openvmm`. The value `microvm` selects `libkrun` on Linux, `vz` on macOS and `openvmm` on Windows. The tests write the backend to the `backend` setting of each test daemon. The `libkrun` backend needs `/dev/kvm`, `vz` needs macOS, and `openvmm` needs Windows with the Windows Hypervisor Platform. |
| `SANDPIT_E2E_RUNSC` | The `runsc` binary. The default is `runsc` in `PATH`. The `gvisor-bin` folder must be next to it. A path that is not an executable file counts as no `runsc`. The `gvisor` backend needs it. |
| `SANDPIT_E2E_REQUIRE` | Set it to `1` to make a missing backend a failure: no `runsc` for `gvisor`, no `/dev/kvm` for `libkrun`, or no Windows Hypervisor Platform for `openvmm`. Without it, the tests skip when the backend is missing. CI sets it. |
| `SANDPIT_E2E_UPSTREAM_CA` | A PEM file with the CA certificates of a TLS proxy between your host and the internet. The tests write it to `network.upstream_ca_file`. |
| `SANDPIT_E2E_TEMPLATE` | The template of the test sandboxes. The default is `alpine:3.22`. The tests pull it one time for each run. |
| `SANDPIT_E2E_BIN` | The folder with `sandpit`, `sandpitd`, `sandpit-vmm` and `sandpit-init`. The default is the `bin` folder of the repository. On Windows, the programs have the `.exe` suffix, and the daemon also finds `sandpit-init` in `lib\guest\<arch>` next to the folder. |
| `SANDPIT_E2E_OPENVMM` | The `openvmm.exe` program of the openvmm backend. The tests write it to `microvm.openvmm_path`. Without it, the daemon finds `openvmm.exe` next to `sandpitd.exe`. |
| `SANDPIT_E2E_<NAME>` | A built copy of a test program in `test/e2e/testdata/<name>`. The variable has the name in upper case, with `_` for `-`. See the table of test programs below. |
| `SANDPIT_E2E_DOCKER_TEMPLATE` | The template of the Docker Engine tests. The default is `docker:29.10.1-dind`, pinned by digest. |
| `SANDPIT_E2E_GIT_TEMPLATE` | The template of the clone mode tests. It must have Git. The default is `alpine/git:v2.54.1`, pinned by digest. |
| `SANDPIT_E2E_AGENT_TEMPLATES` | The templates of the agent smoke tests, as `AGENT=REF` items with commas between them. For example: `copilot=docker-archive:/tmp/copilot.tar,kiro=docker-archive:/tmp/kiro.tar`. The smoke test of an agent that is not in the list skips. |
| `SANDPIT_E2E_SSHD` | The `sshd` program of the tests over SSH, for example `/usr/sbin/sshd`. Each test starts its own `sshd` as the test user on 127.0.0.1, with its own keys and configuration. The tests also need `ssh` in `PATH`. Without the variable, they skip. |
| `SANDPIT_E2E_MOTO` | `1` or the URL of a moto server, for `TestCredentialHelperAWS`. With `1`, the test starts `moto_server` from `PATH`. The test also needs the AWS CLI (`aws`) in `PATH`. Without the variable, the test skips. |
| `SANDPIT_E2E_ORG` | Set it to `1` to run the tests of the organisation policy. They need a test build of `bin/` (`GOFLAGS=-tags=e2e make build`), because only a test build reads `SANDPIT_ORG_POLICY_DIR`. As a normal user, they also need `SANDPIT_E2E_ORG_BUNDLES`. |
| `SANDPIT_E2E_ORG_PREPARE` | The folder for `TestOrgPrepareBundles`. Run that test as root: it writes the policy bundles of the other tests to the folder. Only root can own an organisation policy folder. |
| `SANDPIT_E2E_ORG_BUNDLES` | The folder that `TestOrgPrepareBundles` wrote. The tests of a normal user use these bundles. |
| `SANDPIT_E2E_KIT_TCK` | Set it to `1` to run `TestKitTCK`. `make kit-tck` and `make kit-tck-validate` set it. |
| `SANDPIT_E2E_KIT_TCK_OUT` | An absolute path for the reports of `TestKitTCK`. The default is a temporary folder. |
| `SANDPIT_E2E_NPM` | The `npm` program of the TypeScript SDK tests. The default is `npm` in `PATH`. |
| `SANDPIT_E2E_SDK_PYTHON` | The Python program of the Python SDK tests, with the SDK and its test tools installed. The default is the virtual environment of `make sdk-test` (`.cache/sdk-venv`), else a new virtual environment. |
| `SANDPIT_E2E_VSCODE` | Set it to `1` to run `TestEditorVSCodeServer`. The test downloads the VS Code server from the internet. |
| `SANDPIT_E2E_VSCODE_TEMPLATE` | The template of `TestEditorVSCodeServer`. The default is a Debian image, pinned by digest. |
| `SANDPIT_TEST_REQUIRE_IPV6` | Set it to make a host with no IPv6 a failure in the IPv6 tests. Any value that is not empty, for example `1`, sets it. Without it, these tests skip. The unit tests also read it. CI sets it. |

Some tests copy a small static program into a sandbox. When the variable of
the program is not set, the test builds the program with `go`, one time for
each run. When there is no `go` command, the test skips.

| Program | Variable | Tests |
| --- | --- | --- |
| `test/e2e/testdata/euid` | `SANDPIT_E2E_EUID` | `TestSetuidInGuest` |
| `test/e2e/testdata/portsrv` | `SANDPIT_E2E_PORTSRV` | The port publishing tests |
| `test/e2e/testdata/sshagent` | `SANDPIT_E2E_SSHAGENT` | The SSH agent tests |
| `test/e2e/testdata/fsbench` | `SANDPIT_E2E_FSBENCH` | The benchmarks |
| `test/e2e/testdata/fakebrowser` | `SANDPIT_E2E_FAKEBROWSER` | The OAuth tests. The test daemon runs it as `oauth.open_command`, in place of the web browser of the host. |
| `test/e2e/testdata/oauthclient` | `SANDPIT_E2E_OAUTHCLIENT` | The OAuth tests. It is a small OAuth client in the guest, in place of an agent. |
| `test/e2e/testdata/hostport` | `SANDPIT_E2E_HOSTPORT` | `TestKitHostPort` |
| `test/e2e/testdata/mcpclient` | `SANDPIT_E2E_MCPCLIENT` | The MCP gateway tests. It is a small MCP client in the guest, in place of an agent. |
| `test/e2e/testdata/fakemcp` | `SANDPIT_E2E_FAKEMCP` | The stdio tests of the MCP gateway. It is a small MCP server in a helper sandbox. |

`TestDriverPlugin` and `TestDriverPluginBadHash` build the test plug-in
`internal/backend/plugin/internal/gvisorplug` in the same way, or use
`SANDPIT_E2E_GVISORPLUG`. The daemon runs the plug-in on the host. These
tests need a daemon that runs as root, so they skip as a normal user.

The tests pass as root and as a normal user. CI runs them as a normal user
(rootless). To run them as another user, compile the tests, then run the
test binary as that user:

1. Compile the tests:

   ```console
   $ go test -c -tags e2e -o /tmp/e2e/e2e.test ./test/e2e
   ```

2. Copy `bin/` to a folder that the user can read, for example
   `/tmp/e2e/bin`.

3. Run the test binary as the user:

   ```console
   $ SANDPIT_E2E_BIN=/tmp/e2e/bin /tmp/e2e/e2e.test -test.v -test.timeout 30m
   ```

`scripts/e2e-rootless.sh` does these steps for you. Run it as root, and give
the test user. The user must have subordinate IDs. The script builds the
binaries, copies them and the file of `SANDPIT_E2E_UPSTREAM_CA` to
`/tmp/sandpit-e2e-rootless` (change it with `-d DIR`), compiles the tests,
and runs them as the user. It also builds each test program, and gives it to
the tests in its `SANDPIT_E2E_<NAME>` variable. `-r REGEX` selects the
tests:

```console
$ sudo -E GO="$(command -v go)" scripts/e2e-rootless.sh -r 'TestLifecycle|TestWorkspace' sandtest
```

`sudo -E` keeps the `SANDPIT_E2E_*`, `SANDPIT_TEST_REQUIRE_IPV6` and proxy
variables. `GO` gives the go command, because sudo can change `PATH`.

Some variables make the script do more:

- With `SANDPIT_E2E_ORG`, the script builds `bin/` with `-tags=e2e`. It
  runs `TestOrgPrepareBundles` as root, which writes the policy bundles to
  `DIR-org`. The tests get this folder in `SANDPIT_E2E_ORG_BUNDLES`. The
  parent folder of `DIR` must belong to root, as `/tmp` does.
- With `SANDPIT_E2E_MOTO=1`, the `PATH` of the run also has the folders of
  `moto_server` and `aws`.
- With `SANDPIT_E2E_SSHD`, the script checks that the user can run that
  `sshd`, that `ssh` is in `/usr/local/bin`, `/usr/bin` or `/bin`, and that
  the login shell of the user is not `nologin` or `false`.
- With `SANDPIT_E2E_KIT_TCK=1`, the user must be able to read the
  repository, because `TestKitTCK` builds the adapter and `kit-tck` in it.
  The script gives the run a copy of the Go toolchain when the user cannot
  run `GO`, and keeps the `KIT_TCK_*` variables. It copies the file of
  `KIT_TCK_WAIVERS` to `DIR` when the user cannot read it. The time limit
  of the test binary is 13 hours. Select the suite with
  `-r '^TestKitTCK$/^runtime$'`.

The exit code is the exit code of the tests. The script also fails when
processes of the tests stay after the run.

On Ubuntu 23.10 and later, AppArmor can block user namespaces for the test
binaries. See [docs/troubleshooting.md](docs/troubleshooting.md).

### Test the phase 2 features

This table tells which tests cover each feature of phase 2. The unit tests
run with `make test`. The end-to-end tests use the backend of
`SANDPIT_E2E_BACKEND`, by default gVisor. CI runs the whole end-to-end
suite on gVisor and on libkrun.

| Feature | Unit tests (packages) | End-to-end tests |
| --- | --- | --- |
| Docker Engine on gVisor | `internal/guest/agent`, `internal/backend/gvisor`, `internal/vmm` | `TestDocker` (template `SANDPIT_E2E_DOCKER_TEMPLATE`) |
| Published ports | `internal/portfwd`, `internal/guestproto`, `internal/guest/agent`, `internal/sandbox`, `internal/server`, `internal/gateway`, `internal/cli` | `TestPortPublish`, `TestPortsDaemonRestart`, `TestPortPublishAddress` |
| Bedrock (SigV4) and custom secrets | `internal/credentials`, `internal/server`, `internal/cli` | `TestAWSSigV4`, `TestCustomSecrets` |
| Copilot CLI, OpenCode and Kiro CLI | `internal/agents`, `internal/credentials`, `templates` | `TestAgents`; `TestAgentSmoke` with `SANDPIT_E2E_AGENT_TEMPLATES` |
| SSH agent forwarding | `internal/sshagent`, `internal/approvals`, `internal/guest/agent`, `internal/sandbox`, `internal/cli` | `TestSSHAgent` |
| File event replay | `internal/fsevents`, `internal/guestproto`, `internal/guest/agent`, `internal/sandbox` | `TestFileEvents`, `TestFileEventsSettings` |
| Clone mode | `internal/workspace`, `internal/cli`, `internal/sandbox` | `TestClone` (needs Git on the host; template `SANDPIT_E2E_GIT_TEMPLATE`) |
| libkrun backend | `internal/vmm`, `internal/vmm/krun`, `internal/vmm/vmspec`, `internal/vmm/vmmconf`, `internal/backend/microvm`, `internal/templates`, `internal/guest/agent`, `internal/gateway/netstack`, `internal/sandbox`, `internal/daemon`, `internal/server`, `internal/cli` | The whole suite with `SANDPIT_E2E_BACKEND=libkrun`, and `TestMicroVMOwnKernel`, `TestMicroVMDiskLimit`, `TestMicroVMBaseDiskShared`, `TestMicroVMNoTSI`, `TestMicroVMHelperJail`, `TestMicroVMDaemonRestart` and `TestMicroVMFreePageReporting`. They need `/dev/kvm`. See also [Unit tests with the real libkrun](#unit-tests-with-the-real-libkrun). |
| vz backend (macOS) | `internal/vmm/vz`, `internal/backend/microvm`, `internal/backend/helperproc`, `internal/peercred`, `internal/fsevents`, `internal/daemon`. The tests of the portable code also run on Linux, with a fake VMM. | The whole suite with `SANDPIT_E2E_BACKEND=vz`, only on a Mac that can boot a VM (`e2e-vz.yml`). |
| Memory use | `internal/vmm`, `internal/sandbox`, `internal/server` | `TestStats` |

Run each end-to-end test of a feature as root and as a normal user. A
root daemon and a rootless daemon start the helper of a sandbox in
different ways, so both runs are necessary.

1. Set the variables of the end-to-end tests, for example
   `SANDPIT_E2E_RUNSC`.

2. As root, run the tests with a `-run` pattern:

   ```console
   $ sudo -E env "PATH=$PATH" make e2e E2E_FLAGS='-v -count=1 -timeout 30m -run "TestPortPublish|TestSSHAgent"'
   ```

3. Run the same tests as a normal user with subordinate IDs, for example
   `sandtest`:

   ```console
   $ sudo -E GO="$(command -v go)" scripts/e2e-rootless.sh -r 'TestPortPublish|TestSSHAgent' sandtest
   ```

Some tests need more than a gVisor host:

- The IPv6 cases of the port tests need a host with IPv6. Set
  `SANDPIT_TEST_REQUIRE_IPV6=1` to make a missing IPv6 a failure.
- `TestGVisorReplayProbe` in `internal/guest/agent` runs the file event
  replay in gVisor. It runs only as root, with the `runsc` of
  `SANDPIT_GUEST_RUNSC`, else `runsc` in `PATH`, `/usr/lib/sandpit/runsc`
  or `/usr/local/bin/runsc`. The `gvisor-bin` folder must be next to it.
- `TestStage0Loop` in `internal/guest/agent` makes an ext4 file system on
  a loop device and mounts it. It runs only as root, and it needs
  `unshare` and `losetup`. It uses `SANDPIT_TEST_MKE2FS` (see the table
  above).
- The microVM tests that boot a VM need `/dev/kvm`. See
  [Unit tests with the real libkrun](#unit-tests-with-the-real-libkrun).
  Without `/dev/kvm`, the end-to-end tests of the libkrun backend skip, or
  fail with `SANDPIT_E2E_REQUIRE=1`. Only CI boots a libkrun VM: the jobs
  `kvm-smoke` and `e2e-libkrun`. Both run on x86-64 only, so no job boots
  a libkrun VM on Arm64.
- The vz backend boots only on a Mac. The Intel macOS runners of GitHub can
  boot a VM, and `e2e-vz.yml` runs the end-to-end tests there. The Apple
  silicon runners of GitHub have no nested virtualisation. The `macos` job
  runs there, so it only builds, signs and probes the helper and runs the
  unit tests. To run the end-to-end tests on Apple silicon, use your own
  Mac, or start `e2e-vz.yml` with a self-hosted runner.

#### The end-to-end tests on a Mac

The Intel runners of GitHub are virtual machines too. Such a Mac stops after
some VM starts: after about 17 VMs of Sandpit, and earlier when two VMs run
at the same time. The job then waits for its time limit and ends with no log.
A small program that uses only Virtualization.framework stops the runner in
the same way, after 22 to 35 VM starts, so Sandpit cannot prevent this. No
automatic test ran on a Mac that is not a virtual machine yet.

For this reason, `e2e-vz.yml` runs the tests in rounds, with the program
`test/vzshard`:

- In a round, each Mac runs a few tests. Together, the tests of one Mac start
  at most 10 VMs in the first round, and fewer in the next rounds. The file
  `test/vzshard/vms.txt` has the number of VMs of each test. The last job
  prints the lines that need a change. You can add a new test there, but you
  do not have to.
- A Mac uploads its results at the end. The tests of a Mac that stopped have
  no result, so they run again in the next round.
- A test that failed does not run again.
- The last job, `End-to-end tests (vz)`, writes a summary with the failed
  tests and the tests with no result. It fails when a test failed, or when
  more than 10 % of the tests have no result.

A self-hosted Mac runs all tests in one group.

### Test the phase 3 features

This table tells which tests cover each feature of phase 3. The unit tests
run with `make test`, and the unit tests of the desktop module run with
`make desktop-test`. Run the end-to-end tests of each feature as root and
as a normal user, as for phase 2.

| Feature | Unit tests (packages) | End-to-end tests |
| --- | --- | --- |
| Review mode | `internal/overlay`, `internal/review`, `internal/guestproto`, `internal/guest/agent`, `internal/vmm`, `internal/backend/gvisor`, `internal/backend/microvm`, `internal/sandbox`, `internal/server`, `internal/cli`, `pkg/client` | `TestReviewDiffApply`, `TestReviewConflict`, `TestReviewDiscard`, `TestReviewStopped`, `TestReviewRemove`; `TestKVMReviewOverlay` in `internal/backend/microvm` (needs `/dev/kvm`) |
| OAuth logins | `internal/oauth`, `internal/credentials`, `internal/agents`, `internal/hostopen`, `internal/secrets`, `internal/gateway`, `internal/guest/agent`, `internal/sandbox`, `internal/server`, `internal/cli` | `TestOAuthHostLogin`, `TestOAuthGuestLogin`, `TestOAuthCodexGuest`, `TestOAuthFilesAtStart`, `TestOAuthBrowserPolicy`, `TestOAuthGeminiGuest`, `TestOAuthGeminiHost`; `TestAgentOAuth` with `SANDPIT_E2E_AGENT_TEMPLATES` |
| Template save | `internal/overlay`, `internal/templates`, `internal/templates/savelayer`, `internal/agents`, `internal/guest/agent`, `internal/vmm`, `internal/backend/gvisor`, `internal/backend/microvm`, `internal/sandbox`, `internal/server`, `internal/cli` | `TestTemplateSave`, `TestTemplateSaveRunning`, `TestTemplateSaveReview`; `TestKVMExportVM` in `internal/backend/microvm` (needs `/dev/kvm`) |
| Registry mirror | `internal/mirror`, `internal/gateway`, `internal/guest/agent`, `internal/sandbox`, `internal/daemon`, `internal/server`, `internal/cli` | `TestMirror`, `TestMirrorAllRegistries` |
| Environment files and sandbox labels | `internal/envfile`, `internal/policy`, `internal/sandbox`, `internal/server`, `internal/cli` | `TestEnvFile`, `TestSandboxLabels` |
| Daemon settings, CPU use and the stop of the daemon | `internal/config`, `internal/daemon`, `internal/vmm`, `internal/sandbox`, `internal/server`, `pkg/client` | `TestDaemonSettings`, `TestSandboxCPUUsage`, `TestDaemonShutdownAPI` |
| Daemon user service | `internal/service`, `internal/cli` | `TestServiceE2E` in `internal/service` (see [Other tests on the host](#other-tests-on-the-host)) |
| Desktop app | All packages of `desktop/`, and the front end in `desktop/frontend` (Vitest and Playwright) | `TestDesktopNoSockets`, `TestDesktopTray`, `TestDesktopApproval`, `TestDesktopTerminal`, `TestDesktopNoFrames`, `TestDesktopScreens`, `TestDesktopRealDaemon` (see [End-to-end tests of the desktop app](#end-to-end-tests-of-the-desktop-app)) |
| openvmm backend (Windows) | `internal/vmm/openvmm`, `internal/vmm/vmmconf`, `internal/backend/microvm`, `internal/gateway/netstack`, `internal/winsec`, `internal/neterr`, `internal/winjail`, `internal/fswatch`, `internal/peercred`, `internal/paths`, `internal/secrets`, `internal/fsevents`, `internal/workspace`, `internal/sshagent`, `internal/daemon`, `pkg/client`. Most of these tests run only on Windows. | The suite with `SANDPIT_E2E_BACKEND=openvmm` on a Windows host with the Windows Hypervisor Platform (`e2e-openvmm.yml`); `TestOpenVMMNeedsWindows` on Linux and macOS |

Only CI boots the export VM and the review overlay of a microVM: the
`kvm-smoke` job of `guest.yml` runs the `TestKVM` tests of
`internal/backend/microvm` on x86-64 with `/dev/kvm`. These tests use the
variables of [Unit tests with the real libkrun](#unit-tests-with-the-real-libkrun).

### Test the phase 4 features

This table tells which tests cover each feature of phase 4. The unit tests
run with `make test`, the unit tests of the SDKs with `make sdk-test`, and
the unit tests of the desktop module with `make desktop-test`. Run the
end-to-end tests of each feature as root and as a normal user, as for
phase 2. Some tests need more than a gVisor host. The variables of
[End-to-end tests](#end-to-end-tests) tell which.

| Feature | Unit tests (packages) | End-to-end tests |
| --- | --- | --- |
| Kits | `internal/kits`, `internal/templates`, `internal/templates/layoutstage`, `internal/approvals`, `internal/credentials`, `internal/oauth`, `internal/portfwd`, `internal/sshagent`, `internal/hostopen`, `internal/guestproto`, `internal/guest/agent`, `internal/gateway`, `internal/sandbox`, `internal/server`, `internal/cli`, `test/kittck/adapter` | `TestKitPull`, `TestKitBuild`, `TestKitCreate`, `TestKitLifecycle`, `TestKitApproval`, `TestKitWidening`, `TestKitNetworkV1`, `TestKitNetworkV2`, `TestKitNetworkPhases`, `TestKitNetworkApproval`, `TestKitCredential`, `TestKitOAuth`, `TestKitDockerAuth`, `TestKitRegistry`, `TestKitClipboard`, `TestKitDockerd`, `TestKitDockerdNoEngine`, `TestKitConfine`, `TestKitHostPort`, `TestKitSSH`, `TestKitOpenURL`, `TestKitAutoRestart`, `TestKitSessions`, `TestKitSbx`, `TestKitContext`, `TestKitVolumes`; `TestKitTCK` with `SANDPIT_E2E_KIT_TCK=1` (see [The kit conformance suites](#the-kit-conformance-suites)) |
| MCP gateway | `internal/mcpdef`, `internal/mcpgw`, `internal/gateway`, `internal/credentials`, `internal/agents`, `internal/guest/agent`, `internal/sandbox`, `internal/server`, `internal/cli` | `TestMCPGatewayRemote`, `TestMCPGatewayFilterAndAuth`, `TestMCPGatewayStateful`, `TestMCPGatewayStdio`, `TestMCPPolicyMisuse`; `scripts/mcp-config-check.sh` (see [The MCP configuration check](#the-mcp-configuration-check)) |
| MCP server (`sandpit mcp serve`) | `internal/mcpserve`, `internal/agents`, `internal/cli` | `TestMCPServe`, `TestMCPServeHTTP` |
| Remote daemons, API tokens and scopes | `internal/tokens`, `internal/remotetls`, `internal/hostcreds`, `internal/daemon`, `internal/server`, `api`, `pkg/client`, `internal/cli` | `TestRemoteSSH`, `TestRemoteTLS`, `TestRemoteSocketNeedsToken`, `TestHostAddOverSSH`, `TestToken`, `TestTokenScopes`, `TestLocalToken`. The tests over SSH need `SANDPIT_E2E_SSHD`. |
| Move of a sandbox and template import | `internal/move`, `internal/templates`, `internal/backend/microvm`, `internal/sandbox`, `internal/server`, `pkg/client`, `internal/cli` | `TestMove`, `TestMoveDirect`, `TestMoveKeep`, `TestMoveKit`, `TestMoveMountless`, `TestMoveOverSSH`, `TestMoveOverTLS`, `TestMoveReviewPending`, `TestTemplateImport`, `TestTemplateImportErrors`, `TestTemplateImportRemote` |
| Organisation policy | `internal/orgpolicy`, `internal/policy`, `internal/config`, `internal/daemon`, `internal/sandbox`, `internal/server`, `internal/cli` | `TestOrg`, `TestOrgPolicy`, `TestOrgPolicyFailClosed`, `TestOrgApprovalsOff`, `TestOrgDecisionHook`, `TestOrgPrepareBundles`. They need `SANDPIT_E2E_ORG` and a test build of `bin/`. |
| Hooks | `internal/policy`, `internal/config`, `internal/daemon`, `internal/sandbox` | `TestHooks`, `TestHooksOnlyFromSettings` |
| Event sinks and OCSF | `internal/sinks`, `internal/ocsf`, `internal/events`, `internal/server`, `pkg/client`, `internal/cli` | `TestEventSinks`, `TestPolicyLogOCSF`, `TestSystemEventsOCSF`. The organisation subtest of `TestEventSinks` needs root. |
| Credential helpers and rate limits | `internal/credhelper`, `internal/credhelper/builtin`, `internal/secrets`, `internal/credentials`, `internal/config`, `internal/mcpgw`, `internal/gateway` | `TestCredentialHelper`, `TestCredentialHelperAWS` (needs `SANDPIT_E2E_MOTO`), `TestCredentialRateLimit` |
| Driver plug-ins | `pkg/driverplugin`, `pkg/driverplugin/helperkit`, `pkg/driverplugin/unpack`, `internal/backend/plugin`, `internal/daemon`, `internal/cli` | `TestDriverPlugin`, `TestDriverPluginBadHash` (only as root), `TestUnavailableBackends` |
| SSH endpoint and editors | `internal/editor`, `internal/guest/agent`, `internal/guestproto`, `internal/sandbox`, `internal/server`, `pkg/client`, `internal/cli` | `TestSSHEndpoint`, `TestEditorOpenSSH`, `TestEditorVSCodeServer` (needs `SANDPIT_E2E_VSCODE=1`) |
| Display | `internal/display`, `internal/guest/agent`, `internal/guestproto`, `internal/sandbox`, `internal/server`, `internal/orgpolicy`, `pkg/client`, `internal/cli`, `desktop/internal/bridge`, `desktop/internal/services` | `TestDisplay` (installs TigerVNC, so it needs a network); `TestDesktopDisplay`, `TestDesktopRealDisplay` (see [End-to-end tests of the desktop app](#end-to-end-tests-of-the-desktop-app)) |
| Terminal user interface | `internal/tui`, `internal/termtext`, `internal/recordrule`, `internal/cli` | `TestTUI` |
| SDKs for TypeScript and Python | `sdk/typescript` and `sdk/python` (`make sdk-test`), `test/sdkfake` | `TestSDKTypeScript`, `TestSDKPython`, `TestSDKTypeScriptSSH`, `TestSDKPythonSSH`. They need npm and Python, and the tests over SSH need `SANDPIT_E2E_SSHD`. |
| Docker Agent template | `internal/agents`, `templates` | `TestAgents`; `TestAgentSmoke` with `SANDPIT_E2E_AGENT_TEMPLATES` |
| Desktop app | `desktop/internal/services`, `desktop/internal/opener`, `desktop/internal/approvalui`, and the front end in `desktop/frontend` | `TestDesktopKits`, `TestDesktopOrgPolicy` |

These are the fuzz targets of the features in the table:

| Package | Fuzz targets |
| --- | --- |
| `internal/approvals` | `FuzzKitText` |
| `internal/backend/plugin` | `FuzzEndpointCheck`, `FuzzStatusFromProto` |
| `internal/backend/plugin/internal/gvisorplug` | `FuzzToBackendSpec` |
| `internal/cli` | `FuzzParseKitArg`, `FuzzSelectLayoutImage`, `FuzzSinkHeaderLines`, `FuzzTokenCreateOutput` |
| `internal/config` | `FuzzRateLimit` |
| `internal/credentials` | `FuzzBindingKey`, `FuzzDockerChallenge`, `FuzzDockerConfig`, `FuzzServiceFromKit` |
| `internal/credhelper` | `FuzzHelperOutput`, `FuzzParseGetOutput`, `FuzzParseListOutput`, `FuzzParseVersionOutput` |
| `internal/credhelper/builtin` | `FuzzParseCLIOutput`, `FuzzParseKey`, `FuzzParseRequest` |
| `internal/display` | `FuzzDisplaySize`, `FuzzRFBHandshake` |
| `internal/editor` | `FuzzAlias`, `FuzzIncludeEdit`, `FuzzRenderConfig` |
| `internal/guest/agent` | `FuzzConfineConfig`, `FuzzKitHookResult`, `FuzzKitSessionArgs`, `FuzzMergeAgentFileUnder`, `FuzzResolveImageUser`, `FuzzSSHPayload`, `FuzzSetGitIdentity`, `FuzzTOMLTableGuard` |
| `internal/guestproto` | `FuzzKitClipboardRequest`, `FuzzKitConfigValidate`, `FuzzSSHServe`, `FuzzSpliceKitProfile` |
| `internal/hostcreds` | `FuzzParseHostsFile` |
| `internal/hostopen` | `FuzzParseKitURL` |
| `internal/kits` | `FuzzCommentDescriptor`, `FuzzGrantStore`, `FuzzKitDescriptor`, `FuzzKitPlan`, `FuzzKitState`, `FuzzParseRef` |
| `internal/mcpdef` | `FuzzParseMCPFile` |
| `internal/mcpgw` | `FuzzOAuthAnswer`, `FuzzOAuthChallenge`, `FuzzOAuthMetadata`, `FuzzOAuthRecord`, `FuzzRedactResult`, `FuzzRoutePath`, `FuzzSanitizeTools`, `FuzzSessionID`, `FuzzStdioFrames` |
| `internal/mcpserve` | `FuzzExecOutputRing`, `FuzzHTTPGuard`, `FuzzLoopbackListenAddr`, `FuzzParseTokenFile`, `FuzzReadOneFileTar` |
| `internal/move` | `FuzzDiskExtent`, `FuzzManifest`, `FuzzReadBundle` |
| `internal/oauth` | `FuzzCredentialFile`, `FuzzKitSwap`, `FuzzKitTokenResponse` |
| `internal/ocsf` | `FuzzFromAudit`, `FuzzFromEvent` |
| `internal/orgpolicy` | `FuzzParseDocument`, `FuzzParsePublicKey`, `FuzzVerifyBundle` |
| `internal/policy` | `FuzzDecideOrg` |
| `internal/portfwd` | `FuzzReverseFrame` |
| `internal/recordrule` | `FuzzRule` |
| `internal/remotetls` | `FuzzParseClientBundle` |
| `internal/sandbox` | `FuzzCheckImport`, `FuzzGitIdentitySource`, `FuzzHelperFrames`, `FuzzImportArchive`, `FuzzImportBundle`, `FuzzImportLayout`, `FuzzKitSummary`, `FuzzMovedRef`, `FuzzPlanKits`, `FuzzReadKitState`, `FuzzRedactText`, `FuzzVolumeName` |
| `internal/secrets` | `FuzzHelperRefs` |
| `internal/server` | `FuzzBearer` |
| `internal/sinks` | `FuzzOTLPRecord`, `FuzzSinkEndpoint`, `FuzzSyslogFrame` |
| `internal/sshagent` | `FuzzBoundedSign`, `FuzzKnownHosts` |
| `internal/templates` | `FuzzKitManifest` |
| `internal/templates/layoutstage` | `FuzzStageLayout` |
| `internal/termtext` | `FuzzClean` |
| `internal/tokens` | `FuzzLoadTokens`, `FuzzParseToken` |
| `pkg/client` | `FuzzOCSFStream`, `FuzzParseHost`, `FuzzParseTLSBundle` |
| `pkg/driverplugin` | `FuzzReplyFromProto`, `FuzzSpecFromProto` |
| `test/kittck/adapter` | `FuzzAdapterArgs` |
| `desktop/internal/bridge` | `FuzzDecodeDisplayFrame`, `FuzzParseDisplayOpen` |
| `desktop/internal/opener` | `FuzzEditorURI` |
| `desktop/internal/services` | `FuzzKitApprovalText`, `FuzzMcpText`, `FuzzOrgSinkText`, `FuzzSinkHeaders` |

### End-to-end tests of the desktop app

The end-to-end tests of the desktop app are in `desktop/test/e2e`, with the
build tag `desktope2e`. They run the real app on Linux under Xvfb, on a
private D-Bus session bus. Most tests use a fake daemon
(`desktop/cmd/sandpit-desktop-fake`). `TestDesktopRealDaemon` and
`TestDesktopRealDisplay` use a real `sandpitd` with the gVisor backend.

1. Build the front end:

   ```console
   $ make desktop-frontend
   ```

2. Run the tests:

   ```console
   $ SANDPIT_E2E_RUNSC=/tmp/gvisor/amd64/runsc make desktop-e2e
   ```

The tests start their own Xvfb server and their own bus, so they do not
need `xvfb-run`. They build `sandpit-desktop` (tag `production`),
`sandpit-desktop-e2e` (tags `production` and `desktope2e`) and
`sandpit-desktop-fake`. The test build has a hook on a Unix socket that
runs JavaScript in the windows of the app (see `internal/app/e2ehook.go`).
`make desktop-check-release` refuses a program with the tag `desktope2e`.

These variables change the tests:

| Variable | Use |
| --- | --- |
| `SANDPIT_DESKTOP_E2E_BIN` | A folder with `sandpit-desktop`, `sandpit-desktop-e2e` and `sandpit-desktop-fake`. The tests then build none of them. |
| `SANDPIT_DESKTOP_E2E_SHOTS` | A folder for the screenshots of the tests. The screenshots of `docs/desktop.md` come from this folder (`docs/images/desktop`). |
| `SANDPIT_DESKTOP_E2E_ROOT` | Set it to `1` to run `TestDesktopRealDaemon` and `TestDesktopRealDisplay` as root, with a daemon that runs as root. Without it, the test runs only as a user that is not root, with a rootless daemon, because the app never runs as root. |
| `SANDPIT_E2E_REQUIRE` | Set it to `1` to make a missing Xvfb, `dbus-daemon` or `runsc` a failure. |
| `SANDPIT_TEST_REQUIRE_DBUS` | Set it to `1` to make a missing `dbus-daemon` a failure in the tests of the private bus. |
| `SANDPIT_E2E_RUNSC`, `SANDPIT_E2E_UPSTREAM_CA`, `SANDPIT_E2E_TEMPLATE`, `SANDPIT_E2E_BIN` | The same as for the end-to-end tests. `TestDesktopRealDaemon` and `TestDesktopRealDisplay` use them. Without `SANDPIT_E2E_BIN`, the test builds `sandpit`, `sandpitd`, `sandpit-init` and `sandpit-vmm`. |

To run the tests as another user, compile them, build the programs into a
folder that the user can read, and run the test binary as that user:

```console
$ cd desktop && go test -c -tags desktope2e -o /tmp/desktop-e2e/e2e.test ./test/e2e
$ SANDPIT_DESKTOP_E2E_BIN=/tmp/desktop-e2e/bin SANDPIT_E2E_BIN=/tmp/e2e/bin /tmp/desktop-e2e/e2e.test -test.v -test.run TestDesktopRealDaemon
```

### Other tests on the host

These tests change a part of the host, so they do not run by default:

| Test | How to run it |
| --- | --- |
| `TestServiceE2E` in `internal/service` | Installs, starts, stops and removes the daemon as a per-user service (systemd on Linux, launchd on macOS). Run it as a normal user: `go test -tags servicee2e -run TestServiceE2E -v ./internal/service`. `SANDPIT_SERVICE_E2E_DAEMON` names a `sandpitd` to use. `SANDPIT_SERVICE_E2E_REQUIRE=1` makes a host with no service manager a failure. The `service-linux` job of `desktop.yml` runs it. |
| `TestRealKeychain` and `TestRealKeychainChunks` in `internal/secrets` | Use the real keychain of the user: the keychain of macOS or the Credential Manager of Windows, for example. Set `SANDPIT_TEST_KEYCHAIN=1`. The tests skip when there is no keychain. The `macos` and `windows` jobs of `ci.yml` run them. |

### Fuzz targets

Each parser of guest data and of other untrusted input has a fuzz target.
`make fuzz` runs all fuzz targets of the module and of the desktop module.
To fuzz the targets of some packages for a longer time, give the package
folders to `scripts/fuzz.sh`:

```console
$ FUZZTIME=1m scripts/fuzz.sh ./internal/guestproto ./internal/sshagent
```

These are the fuzz targets of phase 1:

| Package | Fuzz targets |
| --- | --- |
| `internal/agents` | `FuzzWithLabels` |
| `internal/audit` | `FuzzQuery` |
| `internal/ca` | `FuzzLeafHost` |
| `internal/cli` | `FuzzClean` |
| `internal/credentials` | `FuzzHostPattern`, `FuzzPrepare`, `FuzzReplacer` |
| `internal/gateway` | `FuzzDNS`, `FuzzNarrowOnce` |
| `internal/gateway/netstack` | `FuzzClassify`, `FuzzReadDNSTCPMessage` |
| `internal/gateway/sniff` | `FuzzParseClientHello`, `FuzzParseHTTPHead`, `FuzzSniff` |
| `internal/guest/agent` | `FuzzExtract`, `FuzzExtractEntries`, `FuzzParseProcNetTCP` |
| `internal/guestproto` | `FuzzReadTyped` |
| `internal/helperproto` | `FuzzReadJSON` |
| `internal/policy` | `FuzzDecide`, `FuzzParseFile`, `FuzzParsePattern` |
| `internal/sandbox` | `FuzzCheckGuestPath`, `FuzzCleanText`, `FuzzParseExecID`, `FuzzParseState`, `FuzzPlausibleBranch`, `FuzzSanitizeName`, `FuzzValidateName` |
| `internal/server` | `FuzzCheckClientFrame`, `FuzzDecodeJSON`, `FuzzParseCheck`, `FuzzParseExit` |
| `internal/templates/unpack` | `FuzzCleanName`, `FuzzTar` |
| `internal/userns` | `FuzzParseSubIDs` |
| `internal/vmm` | `FuzzParseRunscState`, `FuzzParseStatPPID` |
| `internal/workspace` | `FuzzDangerousKeys`, `FuzzParserMatchesGit` |
| `pkg/client` | `FuzzExtractTar`, `FuzzExtractTarEntries`, `FuzzSSEReader` |

These are the fuzz targets of phase 2:

| Package | Fuzz targets |
| --- | --- |
| `internal/approvals` | `FuzzSignatureText` |
| `internal/backend/helperproc` | `FuzzCleanLogTail`, `FuzzParsePID`, `FuzzParseProcArgs` |
| `internal/backend/microvm` | `FuzzCleanLogTail`, `FuzzParseProbe`, `FuzzParseVZProbe` |
| `internal/cli` | `FuzzGitRemoteCommand`, `FuzzGitRemotePktLine`, `FuzzGitRemoteStderr`, `FuzzStoreManifest` |
| `internal/credentials` | `FuzzParseAWSSecret`, `FuzzPrepareAWS`, `FuzzReplaceHeader`, `FuzzReplaceQuery`, `FuzzSigV4Canonical` |
| `internal/fsevents` | `FuzzParseEvents`, `FuzzStreamEvent` |
| `internal/gateway/netstack` | `FuzzDgramFrame` |
| `internal/guest/agent` | `FuzzDiskBuildFrames`, `FuzzSSHPeerInfo` |
| `internal/guestproto` | `FuzzBootConfig`, `FuzzFSAck`, `FuzzFSBatch`, `FuzzForwardFrames` |
| `internal/portfwd` | `FuzzMappingJSON`, `FuzzParseHostIP` |
| `internal/sandbox` | `FuzzForwardErrorText`, `FuzzGuestLimited`, `FuzzParseStatePorts`, `FuzzReadExecOutput`, `FuzzSSHAgentConn` |
| `internal/server` | `FuzzPutCustomSecret` |
| `internal/sshagent` | `FuzzAgentFrame`, `FuzzParseSignData`, `FuzzSessionBind` |
| `internal/vmm` | `FuzzLineLog`, `FuzzParseCgroupBytes`, `FuzzParseProcCgroup`, `FuzzParsePss` |
| `internal/vmm/vmspec` | `FuzzParse` |
| `internal/vmm/vz` | `FuzzLineLog` |

These are the fuzz targets of phase 3. `FuzzParseSpec` of
`internal/portfwd` replaces `FuzzParsePortSpec` of `internal/cli`. The
packages in `desktop/` are in the desktop module. To fuzz one of them, run
`go test -C desktop`, for example
`go test -C desktop -run '^$' -fuzz '^FuzzParseOpen$' -fuzztime 30s ./internal/bridge`.

| Package | Fuzz targets |
| --- | --- |
| `internal/backend/microvm` | `FuzzParseOpenVMMProbe` |
| `internal/cli` | `FuzzEscapeTerminal` |
| `internal/credentials` | `FuzzPrepareOAuth` |
| `internal/daemon` | `FuzzParseWinProxy` |
| `internal/envfile` | `FuzzLoad` |
| `internal/fsevents` | `FuzzParseNotify` |
| `internal/gateway/netstack` | `FuzzStreamLink` |
| `internal/guest/agent` | `FuzzBrowserShimLine`, `FuzzMergeAgentFile` |
| `internal/guestproto` | `FuzzBrowserOpen`, `FuzzCleanReviewPath`, `FuzzCopyLayerStream`, `FuzzReadNetFrame`, `FuzzReadReviewBatch`, `FuzzReadReviewPrune` |
| `internal/mirror` | `FuzzManifestCheck`, `FuzzParseRequest` |
| `internal/oauth` | `FuzzCallbackQuery`, `FuzzDeviceAnswer`, `FuzzManualCode`, `FuzzManualCodeOnly`, `FuzzMatchAuthorize`, `FuzzParseBrowserURL`, `FuzzParseToken`, `FuzzParseTokenRequest`, `FuzzParseTokenResponse`, `FuzzPlaceholderJWT`, `FuzzProxyRoundTrip` |
| `internal/overlay` | `FuzzOverlayWalk`, `FuzzWriteLayer` |
| `internal/portfwd` | `FuzzParseSpec` |
| `internal/review` | `FuzzApplyRequest`, `FuzzCompare`, `FuzzQuotePath`, `FuzzReadGuestTar`, `FuzzUnified` |
| `internal/sandbox` | `FuzzLabelKey`, `FuzzReadBrowserOpen`, `FuzzReviewState`, `FuzzSaveExcludes` |
| `internal/secrets` | `FuzzChunkHeader` |
| `internal/service` | `FuzzSystemdUnit` |
| `internal/templates/savelayer` | `FuzzFilter`, `FuzzScanner` |
| `internal/vmm` | `FuzzParseCPUStat`, `FuzzParseProcStatTimes`, `FuzzReviewGetPaths` |
| `internal/vmm/openvmm` | `FuzzParseHybridOK` |
| `pkg/client` | `FuzzCheckWindowsName` |
| `desktop/internal/bridge` | `FuzzDecodeClientFrame`, `FuzzParseOpen` |
| `desktop/internal/doctor` | `FuzzParseDoctor` |
| `desktop/internal/logs` | `FuzzParseLogLine` |
| `desktop/internal/notify` | `FuzzNotifyText` |
| `desktop/internal/security` | `FuzzParseRuntimeCall` |
| `desktop/internal/update` | `FuzzCheckRelease`, `FuzzParseManifest` |

The table of the newest features in
[the last test section](#test-the-phase-4-features) lists the other fuzz
targets.

### Benchmarks

The benchmarks are in `test/e2e/bench_test.go`, with the build tags `e2e`
and `bench`. They measure the start of a sandbox, exec, file operations,
the time until the guest sees a change of the host, the replay of host file
events, and memory, on one backend. They use the end-to-end harness, so
they need the same tools and variables as the end-to-end tests.
[docs/design/benchmark.md](docs/design/benchmark.md) gives the method and
the results.

1. Set the variables of the end-to-end tests, for example
   `SANDPIT_E2E_RUNSC`.
2. Run the benchmarks:

   ```console
   $ make bench BENCH_BACKEND=gvisor BENCH_COUNT=10
   ```

These make variables change the benchmarks:

| Variable | Use |
| --- | --- |
| `BENCH_BACKEND` | The backend. It sets `SANDPIT_E2E_BACKEND`. The default is `gvisor`. |
| `BENCH_COUNT` | The number of runs of each benchmark. The default is 10. |
| `BENCH_PATTERN` | The benchmarks to run, as a `go test -bench` pattern. The default is `.` (all benchmarks). |
| `BENCH_FLAGS` | Other `go test` flags. The default is `-timeout 3h`. |
| `BENCH_HOST` | The name of the host in the result file. The default is the short host name (`uname -n` up to the first dot). |

The results go to `bench/<backend>-<host>.txt`. Git ignores the `bench`
folder. The output goes to a `.part` file first. Only a run that passes and
gives at least one benchmark result replaces the result file. A run in
which all benchmarks skip, for example with no `runsc`, fails.

The file workload is `test/e2e/testdata/fsbench`. The benchmarks also run
it on the host, for the host baseline. On a host that is not Linux, they
build it for the host with `go`. On gVisor, run the benchmarks as root to
measure the memory with the cgroup of each sandbox (see
[Memory measurement](docs/design/benchmark.md#memory-measurement)).

Before the first result, the benchmarks write configuration lines, for
example `sandpit-backend: gvisor`. To compare two result files, give both
files to `benchstat` (from `golang.org/x/perf`). To compare two backends,
put the backends in the columns:

```console
$ benchstat -table "" -col sandpit-backend gvisor-host.txt libkrun-host.txt
```

### Generated code

`api/openapi.yaml` defines the daemon API. `pkg/api/api.gen.go` is generated
from it. Do not edit the generated file.

1. Change `api/openapi.yaml`.
2. Run `make generate`.
3. Commit both files.

CI runs `make generate` and fails if the result is not the same as the
committed files.

`pkg/driverplugin/proto/sandpit/driver/v1/driver.proto` defines the
protocol of the driver plug-ins. The Go code in
`pkg/driverplugin/internal/driverpb` is generated from it. buf deletes each
other file in that folder.

1. Change the `.proto` file.
2. Run `make generate-proto`.
3. Commit the `.proto` file and the generated files.

The `proto-check` job of CI runs `make generate-proto` and fails if the
result is not the same as the committed files.

The SDKs have generated code too: `sdk/typescript/src/generated` and
`sdk/python/src/sandpit/_generated`. After a change of
`api/openapi.yaml`, run `make sdk-generate` and commit the result.
`make sdk-check` fails when the generated code is not current.

## Continuous integration

The workflows are in `.github/workflows`. The actions are pinned to full
commit SHAs.

| Workflow | Job | What it does |
| --- | --- | --- |
| `ci.yml` | Format, vet and generated code | `make fmt`, `make vet` and `make vet-windows`, then `make generate` with a check that the committed files did not change. |
| `ci.yml` | Plug-in protocol and its generated code | `make generate-proto` with a check that the files in `pkg/driverplugin` did not change. |
| `ci.yml` | Unit tests (race) | `make test` with `SANDPIT_TEST_REQUIRE_IPV6=1`. The job installs the OpenSSH client and `uidmap`, and turns off the AppArmor restriction of user namespaces, so that the tests of the rootless mode run. |
| `ci.yml` | Fuzz (short, 1/4 to 4/4) | `make fuzz FUZZTIME=10s`, in four parts at the same time. `FUZZSHARD` selects the part. |
| `ci.yml` | Build | `make build` for amd64 and arm64 (with the cross compiler). It checks the architecture of each binary and the `git-remote-sandpit` link. |
| `ci.yml` | macOS (vz backend) | On an Apple-silicon macOS runner: `go vet` with and without cgo, the build of the macOS programs, an ad hoc signature of `sandpit-vmm` with a check of the entitlement, the probe of the helper, and the unit tests of the macOS code with the race detector. `TestRealKeychain` and `TestRealKeychainChunks` run against the login keychain of the runner. The other unit tests also run, but their result does not fail the job. The job cannot boot a VM. |
| `ci.yml` | Windows | On `windows-latest` (amd64) and `windows-11-arm` (arm64), with `CGO_ENABLED=0`: `go vet`, the build of the Windows programs with a check of the architecture, the unit tests of the Windows code (no race detector), and `TestRealKeychain` and `TestRealKeychainChunks` against the Credential Manager. `sandpit doctor` and all other unit tests also run, but their result does not fail the job. The job cannot boot a VM. |
| `ci.yml` | End-to-end tests (gVisor) | `make e2e` as a normal user (rootless), with `SANDPIT_E2E_REQUIRE=1` and `SANDPIT_TEST_REQUIRE_IPV6=1`. The job builds `bin/` and the tests with the tag `e2e`, and root writes the organisation policy bundles to `/opt/sandpit-e2e-org`. Before that, it removes the write access of other users to `/opt`, because the owner check of the bundles refuses a folder that others can write to. It sets `SANDPIT_E2E_ORG=1` and `SANDPIT_E2E_MOTO=1`, with moto and the AWS CLI in a virtual environment. It leaves out the tests of the `remote` and `sdk` jobs. Then it runs `TestOrg` and `TestEventSinks` as root. |
| `ci.yml` | End-to-end tests (remote daemons and move) | The tests of `REMOTE_E2E_TESTS` (`TestRemote`, `TestHostAddOverSSH`, `TestToken`, `TestTemplateImportRemote` and `TestMove`) as a normal user, with the OpenSSH client and server and `SANDPIT_E2E_SSHD=/usr/sbin/sshd`. |
| `ci.yml` | SDKs (TypeScript and Python) | `make sdk-check`, then the end-to-end tests of the SDKs (`SDK_E2E_TESTS`, `^TestSDK`) as a normal user, over the local socket and over SSH. |
| `ci.yml` | SDKs on macOS | `make sdk-check` on an Apple-silicon runner. It has no end-to-end tests. |
| `ci.yml` | SDKs on Windows | The TypeScript type check and lint, ruff and mypy. The unit tests of the SDKs also run, but their result does not fail the job, because the fake daemon has no named pipe. |
| `ci.yml` | Guest artefacts | Calls `guest.yml`, so that a change of `packaging/guest` is tested in the same run. |
| `ci.yml` | End-to-end tests (libkrun) | The whole end-to-end suite with `SANDPIT_E2E_BACKEND=libkrun` on `ubuntu-26.04` with `/dev/kvm`, with the amd64 guest artefacts in `/usr/lib/sandpit`. It also installs `runsc`, `uidmap` and subordinate IDs, because `sandpit doctor` checks them. It leaves out the end-to-end tests of the SDKs. The test timeout is 100 minutes. |
| `guest.yml` | Build | Builds the guest artefacts for amd64 and arm64 with the scripts in `packaging/guest`, or gets them from the cache. The cache key is a hash of the inputs. |
| `guest.yml` | KVM smoke test (amd64) | Boots the guest kernel in the libkrun helper (`TestKVMSmoke` and the real-library tests of `internal/vmm`). Then it boots sandboxes in the microVM driver: the `TestKVM` tests of `internal/backend/microvm`, for example the review overlay (`TestKVMReviewOverlay`) and the export VM (`TestKVMExportVM`). It shows the seccomp and Landlock records of the jail. |
| `e2e-vz.yml` | Programs for macOS, Round 1 to Round 4, End-to-end tests (vz) | Pushes to `main` and pull requests that change the vz backend or its packaging: the end-to-end tests with `SANDPIT_E2E_BACKEND=vz` on Intel macOS runners of GitHub (`macos-15-intel`). It leaves out the end-to-end tests of the SDKs. The first job builds the programs. Each round (`e2e-vz-round.yml`) runs the tests that have no result yet in small groups, one group on each Mac. The last job reads all results: see [The end-to-end tests on a Mac](#the-end-to-end-tests-on-a-mac). On a manual run, the input `run` is a `-run` pattern, and the input `runner` selects the runner. For Apple silicon, select `self-hosted`: a Mac with the labels `self-hosted`, `macOS` and `ARM64`. At the end, each job stops the programs of the run that still run, because the helper of a sandbox keeps running when the daemon stops. A pull request never uses the self-hosted runner. |
| `bench.yml` | Benchmarks | Each week and on a manual run: `make bench` on gVisor and on libkrun. It never runs for a pull request. See [Benchmarks](#benchmarks). |
| `templates.yml` | Build all templates | Pull requests only: builds the base template and all agent templates with `templates/docker-bake.hcl`. It pushes no image. |
| `templates.yml` | Build base | On `main`, each week and on a manual run: builds, pushes and signs the base template. When the repository cannot push to the registry (see `GHCR_TOKEN` in the table below), the job only builds the template and shows a warning. |
| `templates.yml` | Check `<template>` | After the base job: builds each agent template on the digest of the new base image, or on a base template that it builds itself when the base job pushed no image. It pushes no image. |
| `templates.yml` | Smoke test `<template>` | On all events: builds each agent template for amd64 to a Docker archive, and runs `TestAgentSmoke` and `TestAgentOAuth` on it. |
| `agents-latest.yml` | OAuth drift check | Each week and on a manual run: `scripts/oauth-drift.sh --latest`. See [The OAuth drift check](#the-oauth-drift-check). The repository variable `SANDPIT_AGENTS_LATEST=true` turns the workflow on. |
| `agents-latest.yml` | MCP configuration check (latest) | `scripts/mcp-config-check.sh --latest`. See [The MCP configuration check](#the-mcp-configuration-check). |
| `agents-latest.yml` | Smoke test `<template>` (latest) | Builds the templates `claude-code`, `codex` and `gemini` with the latest npm version of the agent, and runs `TestAgentSmoke` and `TestAgentOAuth` on them. It pushes no image. |
| `e2e-openvmm.yml` | Guest artefacts, `openvmm.exe` (amd64) | Calls `guest.yml`, and builds `openvmm.exe` on a GitHub Windows runner with `packaging/windows/build-openvmm.ps1`, or gets it from the cache. |
| `e2e-openvmm.yml` | End-to-end tests (openvmm) | Each night and on a manual run (with an optional `-run` pattern): the probe of the openvmm backend, then the end-to-end tests with `SANDPIT_E2E_BACKEND=openvmm` on a self-hosted runner with the labels `self-hosted`, `Windows` and `X64` and the Windows Hypervisor Platform. The runner runs as a standard user. The repository variable `SANDPIT_E2E_WINDOWS=true` turns the job on. It never runs for a pull request. |
| `desktop.yml` | Desktop unit tests (no GTK) | `go vet`, the unit tests (race) and the fuzz targets of the desktop packages that do not need Wails. |
| `desktop.yml` | Desktop front end | `npm ci --ignore-scripts`, `npm audit` (information only), ESLint, the TypeScript check, Vitest, the build, and the Playwright tests against the mock build of the front end. |
| `desktop.yml` | Desktop bindings are up to date | `make desktop-bindings` must give no change in `desktop/frontend/src/bindings`. |
| `desktop.yml` | Desktop app on Linux (GTK 4) | On Ubuntu 24.04: the tests of the Wails packages, a release build with a test release key (`make desktop-check-release`), the `.deb`, `.rpm` and tarballs with an update manifest, an install of the `.deb`, and `make desktop-e2e` against a rootless gVisor daemon. |
| `desktop.yml` | Desktop app on macOS (arm64 and amd64) | On an Apple silicon runner and on an Intel runner: the unit tests, a release build, the macOS tarball (`packaging/macos/build-tarball.sh`), and `Sandpit.app` and its disk image. The signatures are ad hoc, and the guest files are placeholders. |
| `desktop.yml` | Desktop app on Windows | The unit tests, a release build, an MSI with placeholder files for `openvmm.exe` and the guest files, an install of the MSI, and `sandpit-desktop.exe --version` from the installed files. |
| `desktop.yml` | Daemon user service on Linux (systemd) | `TestServiceE2E` with the systemd user manager of the runner user. |
| `kits.yml` | Kit runtime suite (gVisor, `<part>`) | Each week and on a manual run: `make kit-tck` in four parts at the same time, then an upload of each report. Each part claims some of the capability types (`SANDPIT_KIT_TCK_CLAIM`), because a run of all types takes longer than a hosted runner permits. A failed check that `test/kittck/adapter/waivers.txt` does not name fails the job. See [The kit conformance suites](#the-kit-conformance-suites). |
| `kits.yml` | Kit runtime suite (all parts) | `scripts/kit-tck.sh parts` on the reports of the parts. It fails when no part ran a check. |
| `kits.yml` | Kit validator suite | `make kit-tck-validate`. The example kits build on images of dhi.io. Without the secrets `DHI_USERNAME` and `DHI_TOKEN`, the job validates the test kits only. |
| `kits.yml` | Kit runtime suite (libkrun) | Only on a manual run: `make kit-tck` with `SANDPIT_E2E_BACKEND=libkrun` on a self-hosted runner with the labels `self-hosted`, `Linux` and `X64` and `/dev/kvm`. |
| `kits.yml` | Kit specification drift check | `scripts/kit-tck.sh drift`. It fails when a new version of the kit specification module is out. |
| `helpers-latest.yml` | Helpers against the latest tools | Each week and on a manual run: installs the latest `op`, `vault`, `aws`, `gcloud` and `az`, and moto. Then it runs the `TestLatest` tests of `internal/credhelper/builtin`. The unit tests of each pull request use fixtures in `internal/credhelper/builtin/testdata`. |
| `ocsf-drift.yml` | OCSF schema drift check | Each week and on a manual run: `TestOCSFSchemaDrift` in `internal/ocsf` compares the copy of the OCSF schema in `internal/ocsf/testdata` with schema.ocsf.io. |
| `release.yml` | Guest artefacts, macOS tarballs, `openvmm.exe`, Windows installers, desktop packages, GoReleaser, update manifests, SDK packages, Homebrew formula | See [Releases](#releases). |

`guest.yml` also runs when `internal/vmm`, `internal/backend/microvm`,
`internal/guestproto` or `internal/guest/agent` changes, for the KVM smoke
test. `templates.yml` runs when `templates/` changes. All end-to-end jobs
on Linux set `SANDPIT_TEST_REQUIRE_IPV6=1`. `desktop.yml` runs when
the desktop app, or the Go code or packaging that it uses, changes. The
jobs of `kits.yml`, `helpers-latest.yml` and `ocsf-drift.yml` need a
repository variable (see the table below). The weekly workflows never run for a pull request.

A push and a pull request always run every job of `ci.yml`. For a manual
run, the input `jobs` selects the jobs: `all` (the default), or a list of
job IDs with spaces between them. Use it while you fix one platform:

```console
$ gh workflow run ci.yml --ref my-branch -f jobs="windows macos"
```

The input `e2e_run` is a `go test -run` pattern for the jobs `e2e` and
`e2e-libkrun`. Use it to repeat only some of the end-to-end tests:

```console
$ gh workflow run ci.yml --ref my-branch -f jobs="e2e-libkrun" \
    -f e2e_run='^TestWorkspace'
```

The job IDs are `lint`, `proto-check`, `test`, `fuzz`, `build`, `macos`,
`windows`, `e2e`, `remote`, `sdk`, `sdk-macos`, `sdk-windows`, `guest` and
`e2e-libkrun`. `e2e-libkrun` also runs `guest`. A name that is not a job ID
selects no job.

These repository variables and secrets turn on jobs or give them keys:

| Name | Kind | Use |
| --- | --- | --- |
| `SANDPIT_AGENTS_LATEST` | Variable | `true` turns on `agents-latest.yml`. |
| `GHCR_TOKEN` | Secret | A token with the `write:packages` scope, for the push of the base template to `TEMPLATE_REGISTRY`. The workflow does not use it when the registry is in `ghcr.io/<owner of the repository>`. |
| `GHCR_USER` | Variable | The user name of `GHCR_TOKEN`. The workflow uses it only with that token. |
| `TEMPLATE_REGISTRY` | Variable | The registry of the base template. The default is `ghcr.io/itbm-labs/sandpit`. |
| `SANDPIT_CI_KITS` | Variable | `true` turns on the jobs of `kits.yml`. |
| `SANDPIT_HELPERS_LATEST` | Variable | `true` turns on `helpers-latest.yml`. |
| `SANDPIT_OCSF_DRIFT` | Variable | `true` turns on `ocsf-drift.yml`. |
| `DHI_USERNAME`, `DHI_TOKEN` | Secrets | The login of dhi.io for the example kits of the kit validator suite. Without them, the job validates the test kits only. |
| `SANDPIT_E2E_WINDOWS` | Variable | `true` turns on the end-to-end job of `e2e-openvmm.yml`. Set it only when each self-hosted Windows x64 runner has the Windows Hypervisor Platform. |
| `SANDPIT_RELEASE_DARWIN` | Variable | `true` turns on the macOS tarballs and the Homebrew formula of `release.yml`. The disk images of the desktop app also need it. Set it only after `e2e-vz.yml` passes on the Intel runners of GitHub. |
| `SANDPIT_HOMEBREW_TAP` | Variable | The GitHub repository of the Homebrew tap, in the form `OWNER/homebrew-NAME`. See [Turn on the Homebrew tap](#turn-on-the-homebrew-tap). |
| `SANDPIT_HOMEBREW_TAP_TOKEN` | Secret | A token that can write to the repository of the tap. Without the variable and the token, `release.yml` pushes the formula to no tap. |
| `SANDPIT_RELEASE_WINDOWS` | Variable | `true` turns on the jobs `openvmm` and `windows` of `release.yml`. |
| `SANDPIT_RELEASE_DESKTOP` | Variable | `true` turns on the desktop jobs of `release.yml`. |
| `SANDPIT_RELEASE_SDK` | Variable | `true` turns on the SDK jobs of `release.yml`. See [Releases](#releases). |
| `SANDPIT_UPDATE_PUBLIC_KEY` | Variable | The public release key of the updater of the desktop app (the output of `sandpit-update-manifest public-key`). Without it, the released apps never look for updates. |
| `SANDPIT_UPDATE_KEY` | Secret | The ed25519 private release key in the PKCS#8 PEM form. Only the job `desktop-update-manifest` gets it. |
| `SANDPIT_WINDOWS_CERT_PFX`, `SANDPIT_WINDOWS_CERT_PASSWORD` | Secrets | The Authenticode certificate (a PFX file in base64) and its password. Without them, the Windows files have no signature. |
| `SANDPIT_WINDOWS_TIMESTAMP_URL` | Variable | Another time-stamp service for the Authenticode signature. The default is `http://timestamp.digicert.com`. |

### The OAuth drift check

Sandpit copies some OAuth values from the agents: the client IDs, the
endpoints, the authorize parameters, the redirect forms and the names of
the agent files. A new agent version can change them.
`scripts/oauth-drift.sh` checks the values against the npm packages of
the agents. It downloads the packages with `npm pack`. It never installs
or runs a package.

```console
$ scripts/oauth-drift.sh
$ scripts/oauth-drift.sh --latest codex
$ scripts/oauth-drift.sh gemini@0.71.1
```

With no agent, the script checks `claude-code`, `codex` and `gemini`.
Without `--latest`, it checks the pinned version of the Dockerfile of the
official template. The exit code is 0 when the packages have all values,
1 when a value is missing or a download fails, and 2 for a usage error.
Run the script before you change the pinned version of one of these
agents. It needs `npm` and `node`.

### The MCP configuration check

Sandpit writes an entry for its MCP gateway into the configuration file of
each agent. A new agent version can read this file in a different way.
`scripts/mcp-config-check.sh` installs the npm package of each agent into
a temporary folder. It writes a home folder with the code of the guest
agent: an MCP entry of the user, then the entry of Sandpit. Then it runs
the MCP commands of the agent, and checks that the agent lists both
entries.

```console
$ scripts/mcp-config-check.sh
$ scripts/mcp-config-check.sh --latest codex
```

The agents are `claude`, `codex`, `gemini`, `copilot` and `opencode`. With
no agent, the script checks all of them. It does not check Kiro CLI and
Docker Agent. Without `--latest`, it installs the pinned version of the
Dockerfile of the official template. The script never logs in and sends
no prompt. It runs only on Linux. The exit code is 0 when each agent reads
both entries, 1 when a check or an install fails, and 2 for a usage error.
`NPM` and `GO` give the commands. `TMPDIR` needs about 1 GB of free space.
`TIMEOUT` is the time limit of each agent command in seconds (default
120).

### The kit conformance suites

The kit specification has two conformance suites in the program `kit-tck`:
the runtime suite and the validator suite.
`scripts/kit-tck.sh` builds `kit-tck` and the adapter of Sandpit
(`test/kittck/adapter`), and runs a suite:

```console
$ scripts/kit-tck.sh -o /tmp/kit-tck runtime
$ scripts/kit-tck.sh -o /tmp/kit-tck validate
$ scripts/kit-tck.sh parts REPORT...
$ scripts/kit-tck.sh drift
```

`make kit-tck` and `make kit-tck-validate` run the script in `TestKitTCK`,
against a daemon of the test harness. Use the make targets, unless a daemon
already runs for the script. The output folder (`-o`, default
`.cache/kit-tck`) gets the reports. These variables change the script:

| Variable | Use |
| --- | --- |
| `KIT_TCK_VERSION` | The version of the specification module. The default is the version in `go.mod`. Another version builds `kit-tck` in a temporary module, which needs the network. |
| `KIT_TCK_TIMEOUT` | The time limit of the runtime suite. The default is `9h`. |
| `KIT_TCK_WAIVERS` | The waiver file. The default is `test/kittck/adapter/waivers.txt`. An empty value uses no waivers. |
| `KIT_TCK_KITS` | The test kits of the validator suite. The default is `workload egress`. |
| `KIT_TCK_EXAMPLES` | The example kits of the validator suite. The default is `claude codex`. An empty value builds no example. |
| `KIT_TCK_UNCLAIMED` | The types that Sandpit does not claim, for `parts`. The default is `kvm@1`. |
| `SANDPIT` | The `sandpit` program. The default is `bin/sandpit`, else `sandpit` in `PATH`. |
| `SANDPIT_KIT_TCK_BASE`, `SANDPIT_KIT_TCK_CLAIM` | Values for the adapter. The base is also the base image of the validator suite. |

`parts` reads the JSON reports of runtime runs that each claim some of the
types with `SANDPIT_KIT_TCK_CLAIM`. It fails when a check skipped in all of
them because no run claimed its type. It needs `jq`.

`drift` compares the pinned version of the specification module with the
latest version. It fails when they are not the same.
[docs/kits.md](docs/kits.md#conformance) tells how the adapter works and
how to add a waiver.

## Code rules

- Format all Go code with the `gofmt` of the Go toolchain of `go.mod`
  (`$(go env GOROOT)/bin/gofmt`). `make fmt` checks this. Make sure
  that `go vet` passes.
- Follow the [Google Go style guide](https://google.github.io/styleguide/go/).
- Write comments, error messages and log messages in British English and in
  plain language.
- Treat all data from a guest as untrusted. This includes network frames,
  guest agent replies, tar streams, URLs and file paths.
- Add a fuzz test (`FuzzXxx`) for each parser of guest data.
- Never put a secret value, a header value or a request body in a log, an
  error message, an event or an audit record.
- Keep the exported names and signatures of a package. The doc comments of
  each package are its contract. `docs/design/internals.md` records the
  decisions that connect packages.
- A feature that this version does not have gives a clear error: API code
  `not_implemented` (HTTP 501), CLI exit code 125, and the message
  "<feature> is not available in this version of Sandpit."

## Documentation rules

The user documentation in `docs/` and the package documentation follow
ASD-STE100 Simplified Technical English:

- Write short sentences: not more than 20 words in a procedure, and not more
  than 25 words in a description.
- Use the active voice.
- Write one instruction in each sentence.
- Use the approved words of ASD-STE100 where possible.
- Use one word for one meaning. For example, write "folder" each time, and
  do not also write "directory" for the same thing.
- Write procedures as numbered steps. Put the command of a step in a code
  block.
- Write headings that tell the reader what the section is about.
- Start each page with one short paragraph that tells what the page is for.

Other rules:

- Use British English spelling: "licence" (noun), "organisation",
  "behaviour", "virtualisation".
- Describe only features that work in this version. Do not describe a
  planned feature as available.
- Use the name Docker only to describe compatibility, for example "Sandpit
  runs images that you build with Docker". Do not use Docker logos.
- Do not put real secrets, API keys or tokens in examples.

## Commits and pull requests

- Keep each pull request to one change.
- Write a commit message with a short summary line, a blank line and a
  body that tells why you made the change.
- Run `make lint test` before you push.
- Update the documentation in the same pull request as the code.

### Sign your commits

Each commit must have a `Signed-off-by` line with your real name and email
address. The line certifies that you wrote the change, or that you have the
right to send it under the licence of the project. The full text is below.

To add the line, use `git commit -s`:

```console
$ git commit -s -m "policy: add CIDR rules for IPv6"
```

The commit message then ends with this line:

```text
Signed-off-by: Your Name <you@example.com>
```

To add a sign-off to the last commit, run `git commit --amend -s`. To add it
to all commits of a branch, run `git rebase --signoff main`.

```text
Developer Certificate of Origin
Version 1.1

Copyright (C) 2004, 2006 The Linux Foundation and its contributors.

Everyone is permitted to copy and distribute verbatim copies of this
license document, but changing it is not allowed.


Developer's Certificate of Origin 1.1

By making a contribution to this project, I certify that:

(a) The contribution was created in whole or in part by me and I
    have the right to submit it under the open source license
    indicated in the file; or

(b) The contribution is based upon previous work that, to the best
    of my knowledge, is covered under an appropriate open source
    license and I have the right under that license to submit that
    work with modifications, whether created in whole or in part
    by me, under the same open source license (unless I am
    permitted to submit under a different license), as indicated
    in the file; or

(c) The contribution was provided directly to me by some other
    person who certified (a), (b) or (c) and I have not modified
    it.

(d) I understand and agree that this project and the contribution
    are public and that a record of the contribution (including all
    personal information I submit with it, including my sign-off) is
    maintained indefinitely and may be redistributed consistent with
    this project or the open source license(s) involved.
```

## Releases

A maintainer pushes a tag `vX.Y.Z`. The release workflow
(`.github/workflows/release.yml`) has twelve jobs:

1. Guest artefacts: `guest.yml` builds the guest artefacts for amd64 and
   arm64, or gets them from its cache. It also runs the KVM smoke test.
2. macOS tarballs: `packaging/macos/build-tarball.sh` makes a tarball for
   arm64 on an Apple silicon runner, and a tarball for amd64 on an Intel
   runner. This job is off. The repository variable
   `SANDPIT_RELEASE_DARWIN=true` turns it on. The project publishes no
   macOS files until `e2e-vz.yml` passes on the Intel runners of GitHub.
   Keep the job off until then. Apple silicon is a preview until
   `e2e-vz.yml` also passes on a Mac with Apple silicon. Tell this in the
   release notes. The programs run on macOS 13 and later, and the script
   checks this. `NOTICE` lists
   `github.com/Code-Hex/vz/v3` and `github.com/Code-Hex/go-infinity-channel`
   (both MIT), because the darwin build of `sandpit-vmm` links them. When
   the macOS modules change, update this list. The job signs with a
   Developer ID only when the secrets `APPLE_DEVELOPER_ID_P12`,
   `APPLE_DEVELOPER_ID_PASSWORD` and `APPLE_DEVELOPER_ID_NAME` exist. It
   notarises only when `APPLE_NOTARY_KEY`, `APPLE_NOTARY_KEY_ID` and
   `APPLE_NOTARY_ISSUER` also exist. Without them, it signs ad hoc.
3. `openvmm.exe`: `packaging/windows/build-openvmm.ps1` builds
   `openvmm.exe` for amd64 and arm64 from the OpenVMM source that
   `packaging/guest/VERSIONS` pins.
4. Windows installers: the MSI installers for amd64 and arm64
   (`packaging/windows/sandpit.wxs`) and the winget manifests
   (`scripts/winget-manifest.sh`). The jobs 3 and 4 are off. The
   repository variable `SANDPIT_RELEASE_WINDOWS=true` turns them on. The
   project publishes no Windows files until the openvmm backend is ready.
   The job signs with Authenticode only when the secrets
   `SANDPIT_WINDOWS_CERT_PFX` and `SANDPIT_WINDOWS_CERT_PASSWORD` exist.
5. Desktop app packages: the `.deb` and `.rpm` packages and the tarballs
   of the desktop app for amd64 and arm64, built on Ubuntu 24.04. Ubuntu
   22.04 does not have GTK 4 and WebKitGTK 6.0.
6. Desktop app disk images: for arm64 and amd64, `Sandpit.app` with all
   programs of the macOS tarball, its update archive and the disk image
   (`packaging/macos/make-dmg.sh`). It signs and notarises as the macOS
   tarball job does. The jobs 5 and 6 are off. The repository variable
   `SANDPIT_RELEASE_DESKTOP=true` turns them on. Job 6 also needs
   `SANDPIT_RELEASE_DARWIN=true`.
7. GoReleaser (`.goreleaser.yaml`) runs in an Ubuntu 22.04 container, so
   that `sandpit-vmm` needs only glibc 2.34. `make check-glibc` stops the
   release when `sandpit-vmm` or libkrun needs a newer glibc. The job
   also adds the files of the jobs 2 to 6 that ran to the release.
8. Desktop app update manifests: after the release, the job writes and
   signs the update manifests of the desktop app with
   `sandpit-update-manifest` and the secret `SANDPIT_UPDATE_KEY`. It
   uploads `stable.json` and `beta.json` to the GitHub release with the
   tag `desktop-updates`. A final release goes to the channels stable and
   beta, a pre-release only to beta.
9. SDK packages (`sdk-build`): the job runs `make sdk-check`. Then
   `scripts/sdk-version.sh` writes the version of the tag into the SDK
   files, and the job builds the npm package, the Python wheel and the
   Python source archive. A tag that is not a valid SDK version, for
   example a tag with a `+` part, stops the job.
10. npm package (`sdk-npm`): after the GitHub release, the job publishes
    the npm package `sandpit-sdk` with a provenance statement. A
    pre-release gets the npm tag `next`, and a final release gets
    `latest`.
11. Python packages (`sdk-pypi`): after the GitHub release, the job
    publishes the wheel and the source archive of `sandpit-sdk` to PyPI.
12. Homebrew formula (`homebrew`): after a release with the macOS tarballs,
    `scripts/homebrew-formula.sh` writes the formula `sandpit.rb` from the
    template `packaging/homebrew/sandpit.rb` and from `checksums.txt`. The
    job installs and tests the formula on an Apple silicon runner, and adds
    it to the release. It pushes the formula to a Homebrew tap only when the
    tap is on. See [Turn on the Homebrew tap](#turn-on-the-homebrew-tap).

The jobs 9 to 11 are off. The repository variable
`SANDPIT_RELEASE_SDK=true` turns them on. The jobs use trusted publishing,
so the repository has no npm or PyPI token. Before you turn them on, make
the GitHub environments `npm` and `pypi`. Then add a trusted publisher on
npmjs.com and on PyPI. [docs/sdks.md](docs/sdks.md#publish-the-packages)
gives the steps. npmjs.com adds a trusted publisher only to a package that
exists, so the first version of the npm package may need a publish by hand.

The release is for Linux on x86-64 and Arm64. It has tarballs, `.deb` and
`.rpm` packages, SBOMs, `checksums.txt` and a keyless cosign signature of
`checksums.txt`. The packages and tarballs contain the credential helpers
next to `sandpitd`. The packages also contain `/usr/lib/sandpit/libkrun.so.1`,
`/usr/lib/sandpit/libkrunfw.so.5` and `/usr/lib/sandpit/guest/<arch>/mke2fs`
(in a tarball: `lib/sandpit/...`). The release also has
`sandpit-guest-src_<version>.tar`, the GPL and LGPL source of the guest
kernel, libkrunfw and e2fsprogs (see
[packaging/guest/README.md](packaging/guest/README.md#the-source-archive)).
The release has no macOS, Windows or desktop files while their jobs are
off.

The Windows installer puts the programs, `openvmm.exe` and
`sandpit-desktop.exe` into `bin`, and the guest kernel (`vmlinux` on x64,
`Image` on Arm64), `sandpit-init` and `mke2fs` into `lib\guest\<arch>`.
Its `licenses` folder has `LICENSE.txt`, `NOTICE.txt`,
`openvmm-LICENSE.txt`, `openvmm-third-party.txt` (the licences of the
Rust crates in `openvmm.exe`) and `guest-source.txt`. The Linux packages
and the tarball of the desktop app and `Sandpit.app` have `LICENSE` and
`NOTICE`. When a module or an npm package of the desktop app changes,
update `NOTICE`. Also update `NOTICE` when a Go module with a licence that
asks for a notice comes into a program, and when a runtime dependency of
an SDK changes.

The builds are reproducible: the same commit gives the same static
binaries. `sandpit-vmm` is a cgo build, so its result also depends on the
versions of the C compiler and of glibc. The project publishes the packages
only on the GitHub release. Sandpit has no apt or dnf repository and no
Homebrew tap yet.

To test the release configuration on your computer, put the guest
artefacts in a folder (see the top of `.goreleaser.yaml`), then run:

```console
$ SANDPIT_GUEST_DIR=/tmp/guest GLIBC_MAX=off goreleaser release --snapshot --clean --skip=publish,sign
```

The base template in `templates/base` goes to `ghcr.io/itbm-labs/sandpit`. CI
builds it again each week and signs it with cosign. CI builds the agent templates
only to check their Dockerfiles. The Sandpit binaries embed the agent
folders and `templates/docker-bake.hcl` (the Go package in `templates/`),
and Sandpit builds each agent template on the computer of the user. A
change to a file of an agent folder (but not its README) or to the bake
file gives the template a new name, so that users build it again.

### Turn on the Homebrew tap

Each release with macOS files has the formula `sandpit.rb`. Homebrew installs
a formula only from a tap, which is a Git repository. To give the formula to
users with one command, the owner of the project turns on a tap:

1. Make a public GitHub repository with the name `homebrew-NAME`, for example
   `homebrew-tap`. Add a README file, so that the repository has a first
   commit.
2. Make a fine-grained personal access token. Give it access only to this
   repository, with the permission **Contents: Read and write**.
3. In the Sandpit repository, set the repository variable
   `SANDPIT_HOMEBREW_TAP` to `OWNER/homebrew-NAME`.
4. In the Sandpit repository, set the secret `SANDPIT_HOMEBREW_TAP_TOKEN` to
   the token.
5. Write a note of the date on which the token expires. Make a new token
   before that date.
6. After the first release that uses the tap, change
   [Install with Homebrew](docs/install.md#install-with-homebrew). The command
   for users is then `brew install OWNER/NAME/sandpit`.

The next release writes `Formula/sandpit.rb` in the tap. The job does not
write a pre-release to the tap. It also does not replace a newer version with
an older version. Without the variable or the token, the job changes no tap,
and the release still has the formula.

When GitHub makes the releases of the repository immutable, a job cannot add
a file after the release. The upload of `sandpit.rb` then fails. Do not turn
on immutable releases while the job works in this way.

To write the formula of a release by hand, use its `checksums.txt`:

```console
$ scripts/homebrew-formula.sh -v 1.2.3 -c checksums.txt sandpit.rb
```
