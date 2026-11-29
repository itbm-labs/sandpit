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
  a Mac with Apple silicon, macOS 13 or later and the Xcode Command Line
  Tools. See [Build on macOS](#build-on-macos).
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

## Build

1. Clone the repository.
2. Run `make build`.

The command builds four binaries and the link `git-remote-sandpit` into
`bin/`:

| Binary | Job | Build |
| --- | --- | --- |
| `sandpit` | The command-line tool. Git runs it as `git-remote-sandpit`, the remote helper of clone mode. | Static (`CGO_ENABLED=0`). |
| `sandpitd` | The daemon. | Static (`CGO_ENABLED=0`). |
| `sandpit-vmm` | The helper process of each sandbox. It loads libkrun for the libkrun backend. | cgo (`CGO_ENABLED=1`). It may need only the C library. |
| `sandpit-init` | The guest agent, PID 1 in each sandbox. | Static (`CGO_ENABLED=0`). It must be static. |

The build uses `-trimpath`. It sets the version from the latest Git tag with
`-ldflags -X` into `internal/version`. To set another version, run
`make build VERSION=1.2.3`. At the end, `make check-static` makes sure that
three binaries are static, and that `sandpit-vmm` needs only the C library.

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

`make build` works only on Linux: `sandpit-init` builds only for Linux,
and `make check-static` reads ELF headers. On a Mac, build the programs
with `go build`, as in
[Build the vz backend from source](docs/install.md#build-the-vz-backend-from-source):

- `sandpit` with `CGO_ENABLED=0`.
- `sandpitd` and `sandpit-vmm` with `CGO_ENABLED=1`. `sandpit-vmm` needs
  cgo for Virtualization.framework, and `sandpitd` needs it for the
  FSEvents source of the file event replay.
- `sandpit-init` with `CGO_ENABLED=0 GOOS=linux GOARCH=arm64`, because it
  runs in the Linux guest.

Then sign `sandpit-vmm` with the entitlement
`com.apple.security.virtualization` in `packaging/macos/vz.entitlements`.
An ad hoc signature is enough. Without the entitlement,
Virtualization.framework refuses each VM.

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

### Other make targets

| Command | What it does |
| --- | --- |
| `make install` | Installs the binaries, the `git-remote-sandpit` link and the systemd user unit. `PREFIX` (default `/usr/local`), `BINDIR`, `LIBDIR` (default `/usr/lib/sandpit`) and `DESTDIR` change the folders. Run `make build` first. |
| `make install GUEST_DIR=<dir>` | Also installs the guest artefacts of `GUEST_ARCH` from `<dir>/<arch>`: `libkrun.so.1` and `libkrunfw.so.5` in `LIBDIR`, and `mke2fs` in `LIBDIR/guest/<arch>`. `GUEST_ARCH` is `GOARCH`, else `go env GOARCH`, else the architecture of the host. |
| `make uninstall` | Removes the installed files. |
| `make check-static` | Checks the ELF headers of the binaries in `bin/` (see above). `make build` runs it. |
| `make check-glibc` | Checks the newest glibc version that `GLIBC_CHECK_FILES` (default `bin/sandpit-vmm`) need. `GLIBC_MAX=off` turns the check off. |
| `make guest-tree GUEST_DIR=<dir>` | Copies the guest artefacts of amd64 and arm64 to `bin/guest/<arch>/lib/sandpit` for GoReleaser. When an architecture folder has a `SHA256SUMS` file, the target checks the files against it. It also runs `make check-glibc` on the libraries. |
| `make docs` | Writes `docs/cli.md` from the commands of the CLI. Run it after each change of the CLI. `TestReference` in `internal/cli` fails when the file is not current. |
| `make completions` | Writes the shell completion files to `bin/completions`. |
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
| `make lint` | Checks the format with `gofmt` and runs `go vet`. |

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
| `SANDPIT_E2E_BACKEND` | The backend of the test sandboxes: `gvisor` (the default), `libkrun` or `vz`. The value `microvm` selects `libkrun` on Linux and `vz` on macOS. The tests write the backend to the `backend` setting of each test daemon. The `libkrun` backend needs `/dev/kvm`, and `vz` needs macOS. |
| `SANDPIT_E2E_RUNSC` | The `runsc` binary. The default is `runsc` in `PATH`. The `gvisor-bin` folder must be next to it. A path that is not an executable file counts as no `runsc`. The `gvisor` backend needs it. |
| `SANDPIT_E2E_REQUIRE` | Set it to `1` to make a missing backend a failure: no `runsc` for `gvisor`, or no `/dev/kvm` for `libkrun`. Without it, the tests skip when the backend is missing. CI sets it. |
| `SANDPIT_E2E_UPSTREAM_CA` | A PEM file with the CA certificates of a TLS proxy between your host and the internet. The tests write it to `network.upstream_ca_file`. |
| `SANDPIT_E2E_TEMPLATE` | The template of the test sandboxes. The default is `alpine:3.22`. The tests pull it one time for each run. |
| `SANDPIT_E2E_BIN` | The folder with `sandpit`, `sandpitd`, `sandpit-vmm` and `sandpit-init`. The default is the `bin` folder of the repository. |
| `SANDPIT_E2E_<NAME>` | A built copy of a test program in `test/e2e/testdata/<name>`. The variable has the name in upper case, with `_` for `-`. See the table of test programs below. |
| `SANDPIT_E2E_DOCKER_TEMPLATE` | The template of the Docker Engine tests. The default is `docker:29.10.1-dind`, pinned by digest. |
| `SANDPIT_E2E_GIT_TEMPLATE` | The template of the clone mode tests. It must have Git. The default is `alpine/git:v2.54.1`, pinned by digest. |
| `SANDPIT_E2E_AGENT_TEMPLATES` | The templates of the agent smoke tests, as `AGENT=REF` items with commas between them. For example: `copilot=docker-archive:/tmp/copilot.tar,kiro=docker-archive:/tmp/kiro.tar`. The smoke test of an agent that is not in the list skips. |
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
| vz backend (macOS) | `internal/vmm/vz`, `internal/backend/microvm`, `internal/backend/helperproc`, `internal/peercred`, `internal/fsevents`, `internal/daemon`. The tests of the portable code also run on Linux, with a fake VMM. | The whole suite with `SANDPIT_E2E_BACKEND=vz`, only on a Mac with Apple silicon (`e2e-vz.yml`). |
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
- The vz backend boots only on a Mac with Apple silicon. The macOS runners
  of GitHub have no nested virtualisation, so the `macos` job only builds,
  signs and probes the helper and runs the unit tests. `e2e-vz.yml` runs
  the end-to-end tests on a self-hosted runner.

Each parser of guest data has a fuzz target. To fuzz the targets of some
packages for a longer time, give the package folders to
`scripts/fuzz.sh`:

```console
$ FUZZTIME=1m scripts/fuzz.sh ./internal/guestproto ./internal/sshagent
```

These are the fuzz targets of phase 2:

| Package | Fuzz targets |
| --- | --- |
| `internal/approvals` | `FuzzSignatureText` |
| `internal/backend/helperproc` | `FuzzCleanLogTail`, `FuzzParsePID`, `FuzzParseProcArgs` |
| `internal/backend/microvm` | `FuzzCleanLogTail`, `FuzzParseProbe`, `FuzzParseVZProbe` |
| `internal/cli` | `FuzzGitRemoteCommand`, `FuzzGitRemotePktLine`, `FuzzGitRemoteStderr`, `FuzzParsePortSpec`, `FuzzStoreManifest` |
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

## Continuous integration

The workflows are in `.github/workflows`. The actions are pinned to full
commit SHAs.

| Workflow | Job | What it does |
| --- | --- | --- |
| `ci.yml` | Format, vet and generated code | `make fmt` and `make vet`, then `make generate` with a check that the committed files did not change. |
| `ci.yml` | Unit tests (race) | `make test` with `SANDPIT_TEST_REQUIRE_IPV6=1`. The job installs the OpenSSH client. |
| `ci.yml` | Fuzz (short) | `make fuzz FUZZTIME=20s`. |
| `ci.yml` | Build | `make build` for amd64 and arm64 (with the cross compiler). It checks the architecture of each binary and the `git-remote-sandpit` link. |
| `ci.yml` | macOS (vz backend) | On an Apple-silicon macOS runner: `go vet` with and without cgo, the build of the macOS programs, an ad hoc signature of `sandpit-vmm` with a check of the entitlement, the probe of the helper, and the unit tests of the macOS code with the race detector. The other unit tests also run, but their result does not fail the job. The job cannot boot a VM. |
| `ci.yml` | End-to-end tests (gVisor) | `make e2e` as a normal user (rootless), with `SANDPIT_E2E_REQUIRE=1` and `SANDPIT_TEST_REQUIRE_IPV6=1`. |
| `ci.yml` | Guest artefacts | Calls `guest.yml`, so that a change of `packaging/guest` is tested in the same run. |
| `ci.yml` | End-to-end tests (libkrun) | The whole end-to-end suite with `SANDPIT_E2E_BACKEND=libkrun` on `ubuntu-26.04` with `/dev/kvm`, with the amd64 guest artefacts in `/usr/lib/sandpit`. It also installs `runsc`, `uidmap` and subordinate IDs, because `sandpit doctor` checks them. The test timeout is 100 minutes. |
| `guest.yml` | Build | Builds the guest artefacts for amd64 and arm64 with the scripts in `packaging/guest`, or gets them from the cache. The cache key is a hash of the inputs. |
| `guest.yml` | KVM smoke test (amd64) | Boots the guest kernel in the libkrun helper (`TestKVMSmoke` and the real-library tests of `internal/vmm`). It shows the seccomp and Landlock records of the jail. |
| `e2e-vz.yml` | End-to-end tests (vz) | A maintainer starts it by hand (`workflow_dispatch`). It runs the end-to-end tests with `SANDPIT_E2E_BACKEND=vz` on a self-hosted runner with the labels `self-hosted`, `macOS` and `ARM64`. At the end, it stops each program of the run that still runs, because the helper of a sandbox keeps running when the daemon stops. It never runs for a pull request. |
| `bench.yml` | Benchmarks | Each week and on a manual run: `make bench` on gVisor and on libkrun. It never runs for a pull request. See [Benchmarks](#benchmarks). |
| `templates.yml` | Build all templates | Pull requests only: builds the base template and all agent templates with `templates/docker-bake.hcl`. It pushes no image. |
| `templates.yml` | Build base | On `main`, each week and on a manual run: builds, pushes and signs the base template. |
| `templates.yml` | Check `<template>` | After the base job: builds each agent template on the digest of the new base image. It pushes no image. |
| `templates.yml` | Smoke test `<template>` | On all events: builds each agent template for amd64 to a Docker archive, and runs `TestAgentSmoke` on it. |
| `release.yml` | Guest artefacts, macOS tarball, GoReleaser | See [Releases](#releases). |

`guest.yml` also runs when `internal/vmm`, `internal/guestproto` or
`internal/guest/agent` changes, for the KVM smoke test. `templates.yml`
runs when `templates/` changes. All end-to-end jobs set
`SANDPIT_TEST_REQUIRE_IPV6=1`.

## Code rules

- Format all Go code with `gofmt`. Make sure that `go vet` passes.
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
- A feature of a later phase gives a clear error: API code
  `not_implemented` (HTTP 501), CLI exit code 125, and the message
  "<feature> comes in phase N of the Sandpit roadmap."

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
- Describe only features that work in the current phase as available. Mark
  each later feature with its phase, for example "(phase 2)".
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
(`.github/workflows/release.yml`) has three jobs:

1. Guest artefacts: `guest.yml` builds the guest artefacts for amd64 and
   arm64, or gets them from its cache. It also runs the KVM smoke test.
2. macOS tarball: this job is off. The repository variable
   `SANDPIT_RELEASE_DARWIN=true` turns it on. The project publishes no
   macOS files until `e2e-vz.yml` has passed once on a Mac with Apple
   silicon. Keep the job off until then. Before the first release with
   macOS files, add `github.com/Code-Hex/vz/v3` and
   `github.com/Code-Hex/go-infinity-channel` (both MIT) to `NOTICE`: the
   darwin build of `sandpit-vmm` links them. Also change the job to build
   `sandpitd` with `CGO_ENABLED=1`. The job builds it with `CGO_ENABLED=0`
   now, and such a `sandpitd` gives no file event replay on macOS (see
   [Build on macOS](#build-on-macos)). The job signs with a Developer
   ID only when the secrets `APPLE_DEVELOPER_ID_P12`,
   `APPLE_DEVELOPER_ID_PASSWORD` and `APPLE_DEVELOPER_ID_NAME` exist. It
   notarises only when `APPLE_NOTARY_KEY`, `APPLE_NOTARY_KEY_ID` and
   `APPLE_NOTARY_ISSUER` also exist. Without them, it signs ad hoc.
3. GoReleaser (`.goreleaser.yaml`) runs in an Ubuntu 22.04 container, so
   that `sandpit-vmm` needs only glibc 2.34. `make check-glibc` stops the
   release when `sandpit-vmm` or libkrun needs a newer glibc.

The release is for Linux on x86-64 and Arm64. It has tarballs, `.deb` and
`.rpm` packages, SBOMs, `checksums.txt` and a keyless cosign signature of
`checksums.txt`. The packages contain `/usr/lib/sandpit/libkrun.so.1`,
`/usr/lib/sandpit/libkrunfw.so.5` and `/usr/lib/sandpit/guest/<arch>/mke2fs`
(in a tarball: `lib/sandpit/...`). The release also has
`sandpit-guest-src_<version>.tar`, the GPL and LGPL source of the guest
kernel, libkrunfw and e2fsprogs (see
[packaging/guest/README.md](packaging/guest/README.md#the-source-archive)).
The release has no macOS files while the macOS job is off.

The builds are reproducible: the same commit gives the same static
binaries. `sandpit-vmm` is a cgo build, so its result also depends on the
versions of the C compiler and of glibc. The project publishes the packages
only on the GitHub release. The signed apt and dnf repositories and their
repository key come in a later phase.

To test the release configuration on your computer, put the guest
artefacts in a folder (see the top of `.goreleaser.yaml`), then run:

```console
$ SANDPIT_GUEST_DIR=/tmp/guest GLIBC_MAX=off goreleaser release --snapshot --clean --skip=publish,sign
```

The base template in `templates/base` goes to `ghcr.io/sandpit`. CI builds
it again each week and signs it with cosign. CI builds the agent templates
only to check their Dockerfiles. The Sandpit binaries embed the agent
folders and `templates/docker-bake.hcl` (the Go package in `templates/`),
and Sandpit builds each agent template on the computer of the user. A
change to a file of an agent folder (but not its README) or to the bake
file gives the template a new name, so that users build it again.
