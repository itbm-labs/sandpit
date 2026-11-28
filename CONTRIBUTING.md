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

- Linux on x86-64 or Arm64. The macOS backend (vz) needs a Mac to build
  and to test it.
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

### Benchmarks

The benchmarks measure the start of a sandbox, exec, file operations and
memory on one backend. They use the end-to-end harness, so they need the
same tools and variables as the end-to-end tests.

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

To compare two result files, give both files to `benchstat` (from
`golang.org/x/perf`).

### Generated code

`api/openapi.yaml` defines the daemon API. `pkg/api/api.gen.go` is generated
from it. Do not edit the generated file.

1. Change `api/openapi.yaml`.
2. Run `make generate`.
3. Commit both files.

CI runs `make generate` and fails if the result is not the same as the
committed files.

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

A maintainer pushes a tag `vX.Y.Z`. The release workflow runs GoReleaser
(`.goreleaser.yaml`). The release has tarballs, `.deb` and `.rpm` packages,
SBOMs, `checksums.txt` and a keyless cosign signature of `checksums.txt`.
The builds are reproducible: the same commit gives the same binaries.
Phase 1 publishes the packages only on the GitHub release. The signed apt
and dnf repositories and their repository key come in a later phase.

The base template in `templates/base` goes to `ghcr.io/sandpit`. CI builds
it again each week and signs it with cosign. CI builds the agent templates
only to check their Dockerfiles. The Sandpit binaries embed the agent
folders and `templates/docker-bake.hcl` (the Go package in `templates/`),
and Sandpit builds each agent template on the computer of the user. A
change to a file of an agent folder (but not its README) or to the bake
file gives the template a new name, so that users build it again.
