# Test Sandpit

This page is for contributors. It tells how to run each kind of test: the
unit tests, the end-to-end tests, the fuzz tests, the kit conformance
suites and the benchmarks. It also tells which tests cover each feature.
For the tests that CI runs, see [Continuous integration](ci.md).

## The test commands

| Command | What it does |
| --- | --- |
| `make test` | Runs all unit tests with the race detector. `TEST_FLAGS` gives more flags to `go test`. `GO_TEST` is the command that runs the tests. See [The test runner of the CI](ci.md#the-test-runner-of-the-ci). |
| `make test-short` | Runs the unit tests in short mode. Tests that need the network do not run. |
| `make fuzz` | Runs each fuzz target (`FuzzXxx`) for 10 seconds. Set `FUZZTIME=1m` for a longer run. |
| `make e2e` | Runs the end-to-end tests in `test/e2e` (build tag `e2e`). `E2E_FLAGS` (default `-v -count=1 -timeout 30m`) are the flags of `go test`. `GO_TEST` is the command that runs the tests. |
| `make bench` | Runs the benchmarks in `test/e2e` (build tags `e2e` and `bench`). See [Benchmarks](#benchmarks). |
| `make lint` | Checks the format with `gofmt`, and runs `go vet` and `make staticcheck`. It uses the `gofmt` of the Go toolchain of `go.mod`, which can be another version than the `gofmt` in `PATH`. Set `GOFMT` to use another program. |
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

### Waits in tests

A busy host can stop a goroutine or a process for seconds. A test must pass
there too. Obey these rules:

- Do not sleep for a fixed time and then take for granted that another
  goroutine is ready. Wait for a signal of the code under test: a channel, a
  hook, a log line or an answer.
- Use `testing/synctest` for code with timers and no network, files or other
  processes. Its clock is a fake one, so the test is quick and each time
  limit is exact.
- Use `waittest.Until` of `internal/waittest` for a condition that the test
  can read. Use `waittest.Blocked` to wait until callers wait in a function.
- Use a long limit for a wait. The limit counts only when the test fails.
- A fixed sleep is correct only when the test shows that nothing happens. A
  slow host can then hide an error, but it cannot make the test fail.
- When a test fails one time, find the cause. The cause can be an error in
  Sandpit. Do not run the test again until it passes.

To find a test that fails sometimes, run it many times with few and with
many threads:

```console
$ go test -race -count=100 -cpu 1,4 -run 'TestTimeout' ./internal/approvals
```

### Unit tests on Windows and macOS

CI runs the unit tests of all packages on Linux, macOS and Windows. A test
that fails on one of them fails the job.

To write a test that runs on each system:

- Use `hosttest.Path` of `internal/hosttest` for a path that must be absolute
  and that does not exist. `/etc/x` is not an absolute path on Windows.
- Use `hosttest.CheckMode` to check the permission bits of a file. Windows
  has no such bits. The function checks there only that the owner can write to
  the file.
- Close each file before the end of the test. Windows does not remove an open
  file.
- Do not start a shell script as a fake program. Use the test program, or a Go
  program that the test builds.

Some tests were written for Linux and fail on Windows.
`test/testrun/windows-failures.txt` names these tests, with the reason. A
failure of a test in this file does not fail the job. A test that stops its
test program always fails the job, also when it is in the file, because the
later tests of the package do not run. Examples are a panic, an `os.Exit` and
a time limit. CI shows a notice for each test of the file that did not fail.
When you correct a test, remove it from the file. Do not add a test when the
code or the test can be corrected.

## Unit tests with the real libkrun

The unit tests of `internal/vmm` and `internal/vmm/krun` use a fake libkrun
that they build with the C compiler. Some tests also use the real libraries
when you give them. Build the libraries with the scripts in
[packaging/guest](../../packaging/guest/README.md). These variables turn on the
tests:

| Variable | Use |
| --- | --- |
| `SANDPIT_TEST_LIBKRUN` | The path of a real `libkrun.so.1`. Set it together with `SANDPIT_TEST_LIBKRUNFW`. The tests load the libraries and configure a VM. On a host with no `/dev/kvm`, they also check that the helper stops with a clear error. |
| `SANDPIT_TEST_LIBKRUNFW` | The path of a real `libkrunfw.so.5`, the guest kernel. Set it together with `SANDPIT_TEST_LIBKRUN`. |
| `SANDPIT_TEST_KVM_SMOKE` | Set it to `1` to run `TestKVMSmoke`. The test boots the guest kernel in the libkrun helper with a test init. It needs `/dev/kvm` and the two variables above. The `kvm-smoke` job of `.github/workflows/guest.yml` runs it. |
| `SANDPIT_TEST_KVM_SECCOMP_LOG` | Set it to `1` to run `TestKVMSmoke` with the seccomp log mode of the helper. The kernel then logs each system call that the filter would refuse, and the call does not fail. |
| `SANDPIT_TEST_MKE2FS` | A static `mke2fs` for the stage 0 test of the guest agent (`internal/guest/agent`). The default is `/usr/lib/sandpit/guest/<arch>/mke2fs`, then the `mke2fs` of the host. |
| `SANDPIT_TEST_FREEZE_DIR` | A folder on a file system that nothing else uses, for example a loop device with ext4. `TestFreezeDisk` (`internal/guest/agent`) then freezes this file system with `FIFREEZE`. It needs root. |

For example, with the artefacts of `packaging/guest` in `out/amd64`:

```console
$ export SANDPIT_TEST_LIBKRUN=$PWD/out/amd64/libkrun.so.1
$ export SANDPIT_TEST_LIBKRUNFW=$PWD/out/amd64/libkrunfw.so.5
$ SANDPIT_TEST_KVM_SMOKE=1 go test -count=1 -run '^TestKVMSmoke$' ./internal/vmm
```

## End-to-end tests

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

### The variables of the end-to-end tests

These variables change the end-to-end tests:

| Variable | Use |
| --- | --- |
| `SANDPIT_E2E_BACKEND` | The backend of the test sandboxes: `gvisor` (the default), `libkrun`, `vz` or `openvmm`. The value `microvm` selects `libkrun` on Linux, `vz` on macOS and `openvmm` on Windows. The tests write the backend to the `backend` setting of each test daemon. The `libkrun` backend needs `/dev/kvm`, `vz` needs macOS, and `openvmm` needs Windows with the Windows Hypervisor Platform. |
| `SANDPIT_E2E_RUNSC` | The `runsc` binary. The default is `runsc` in `PATH`. The `gvisor-bin` folder must be next to it. A path that is not an executable file counts as no `runsc`. The `gvisor` backend needs it. |
| `SANDPIT_E2E_REQUIRE` | Set it to `1` to make a missing backend a failure: no `runsc` for `gvisor`, no `/dev/kvm` for `libkrun`, or no Windows Hypervisor Platform for `openvmm`. Without it, the tests skip when the backend is missing. CI sets it. |
| `SANDPIT_E2E_LOGS` | A folder for the logs of the failed tests. Each failed test gets a folder with the logs of its daemons and of its helpers. The folder also gets the logs of the shared daemon when that daemon does not start or stop. Without the variable, the test shows only the end of the daemon log. CI sets it. |
| `SANDPIT_E2E_UPSTREAM_CA` | A PEM file with the CA certificates of a TLS proxy between your host and the internet. The tests write it to `network.upstream_ca_file`. |
| `SANDPIT_E2E_TEMPLATE` | The template of the test sandboxes. The default is `alpine:3.22`. The tests pull it one time for each run. |
| `SANDPIT_E2E_BIN` | The folder with `sandpit`, `sandpitd`, `sandpit-vmm` and `sandpit-init`. The default is the `bin` folder of the repository. On Windows, the programs have the `.exe` suffix, and the daemon also finds `sandpit-init` in `lib\guest\<arch>` next to the folder. |
| `SANDPIT_E2E_OPENVMM` | The `openvmm.exe` program of the openvmm backend. The tests write it to `microvm.openvmm_path`. Without it, the daemon finds `openvmm.exe` next to `sandpitd.exe`. |
| `SANDPIT_E2E_<NAME>` | A built copy of a test program in `test/e2e/testdata/<name>`. The variable has the name in upper case, with `_` for `-`. See [The test programs](#the-test-programs). |
| `SANDPIT_E2E_BASE_TEMPLATE` | The template of `BenchmarkStart/base`. The default is `ghcr.io/itbm-labs/sandpit/base:1`. |
| `SANDPIT_E2E_DOCKER_TEMPLATE` | The template of the Docker Engine tests. The default is `docker:29.10.1-dind`, pinned by digest. |
| `SANDPIT_E2E_GIT_TEMPLATE` | The template of the clone mode tests. It must have Git. The default is `alpine/git:v2.54.1`, pinned by digest. |
| `SANDPIT_E2E_AGENT_TEMPLATES` | The templates of the agent smoke tests, as `AGENT=REF` items with commas between them. For example: `copilot=docker-archive:/tmp/copilot.tar,kiro=docker-archive:/tmp/kiro.tar`. The smoke test of an agent that is not in the list skips. `TestAgentSmokeTerminal` also needs a pseudo terminal, so it skips on Windows. |
| `SANDPIT_E2E_BASE_TEMPLATES` | The base templates of `TestBaseTemplates`, as `NAME=REF` items with commas between them. The names are `slim`, `docker` and `full`. For example: `slim=docker-archive:/tmp/base-slim.tar`. The test of a name that is not in the list skips. |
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

### The test programs

Some tests copy a small static program into a sandbox. When the variable of
the program is not set, the test builds the program with `go`, one time for
each run. When there is no `go` command, the test skips.

| Program | Variable | Tests |
| --- | --- | --- |
| `test/e2e/testdata/euid` | `SANDPIT_E2E_EUID` | `TestSetuidInGuest` |
| `test/e2e/testdata/portsrv` | `SANDPIT_E2E_PORTSRV` | The port publishing tests |
| `test/e2e/testdata/sshagent` | `SANDPIT_E2E_SSHAGENT` | The SSH agent tests |
| `test/e2e/testdata/fsbench` | `SANDPIT_E2E_FSBENCH` | The benchmarks |
| `test/e2e/testdata/netbench` | `SANDPIT_E2E_NETBENCH` | The network benchmarks |
| `test/e2e/testdata/fakebrowser` | `SANDPIT_E2E_FAKEBROWSER` | The OAuth tests. The test daemon runs it as `oauth.open_command`, in place of the web browser of the host. |
| `test/e2e/testdata/oauthclient` | `SANDPIT_E2E_OAUTHCLIENT` | The OAuth tests. It is a small OAuth client in the guest, in place of an agent. |
| `test/e2e/testdata/hostport` | `SANDPIT_E2E_HOSTPORT` | `TestKitHostPort` |
| `test/e2e/testdata/mcpclient` | `SANDPIT_E2E_MCPCLIENT` | The MCP gateway tests. It is a small MCP client in the guest, in place of an agent. |
| `test/e2e/testdata/fakemcp` | `SANDPIT_E2E_FAKEMCP` | The stdio tests of the MCP gateway. It is a small MCP server in a helper sandbox. |

`TestDriverPlugin` and `TestDriverPluginBadHash` build the test plug-in
`internal/backend/plugin/internal/gvisorplug` in the same way, or use
`SANDPIT_E2E_GVISORPLUG`. The daemon runs the plug-in on the host. These
tests need a daemon that runs as root, so they skip as a normal user.

### Run the tests as another user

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
binaries. See [docs/troubleshooting.md](../troubleshooting.md).

## The tests of each feature

These tables tell which tests cover each feature. The unit tests run with
`make test`. The unit tests of the SDKs run with `make sdk-test`, and the
unit tests of the desktop module with `make desktop-test`. The end-to-end
tests use the backend of `SANDPIT_E2E_BACKEND`, by default gVisor. CI runs
the whole end-to-end suite on gVisor and on libkrun.

### Isolation and backends

| Feature | Unit tests (packages) | End-to-end tests |
| --- | --- | --- |
| libkrun backend | `internal/vmm`, `internal/vmm/krun`, `internal/vmm/vmspec`, `internal/vmm/vmmconf`, `internal/backend/microvm`, `internal/templates`, `internal/guest/agent`, `internal/gateway/netstack`, `internal/sandbox`, `internal/daemon`, `internal/server`, `internal/cli` | The whole suite with `SANDPIT_E2E_BACKEND=libkrun`, and `TestMicroVMOwnKernel`, `TestMicroVMDiskLimit`, `TestMicroVMBaseDiskShared`, `TestMicroVMNoTSI`, `TestMicroVMHelperJail`, `TestMicroVMDaemonRestart` and `TestMicroVMFreePageReporting`. They need `/dev/kvm`. See also [Unit tests with the real libkrun](#unit-tests-with-the-real-libkrun). |
| vz backend (macOS) | `internal/vmm/vz`, `internal/backend/microvm`, `internal/backend/helperproc`, `internal/peercred`, `internal/fsevents`, `internal/daemon`. The tests of the portable code also run on Linux, with a fake VMM. | The whole suite with `SANDPIT_E2E_BACKEND=vz`, only on a Mac that can boot a VM (`e2e-vz.yml`). |
| openvmm backend (Windows) | `internal/vmm/openvmm`, `internal/vmm/vmmconf`, `internal/backend/microvm`, `internal/gateway/netstack`, `internal/winsec`, `internal/neterr`, `internal/winjail`, `internal/fswatch`, `internal/peercred`, `internal/paths`, `internal/secrets`, `internal/fsevents`, `internal/workspace`, `internal/sshagent`, `internal/daemon`, `pkg/client`. Most of these tests run only on Windows. | The suite with `SANDPIT_E2E_BACKEND=openvmm` on a Windows host with the Windows Hypervisor Platform (`e2e-openvmm.yml`); `TestOpenVMMNeedsWindows` on Linux and macOS |
| Driver plug-ins | `pkg/driverplugin`, `pkg/driverplugin/helperkit`, `pkg/driverplugin/unpack`, `internal/backend/plugin`, `internal/daemon`, `internal/cli` | `TestDriverPlugin`, `TestDriverPluginBadHash` (only as root), `TestUnavailableBackends` |
| Docker Engine on gVisor | `internal/guest/agent`, `internal/backend/gvisor`, `internal/vmm` | `TestDocker` (template `SANDPIT_E2E_DOCKER_TEMPLATE`) |
| Memory use | `internal/vmm`, `internal/sandbox`, `internal/server` | `TestStats` |

### Workspaces and templates

| Feature | Unit tests (packages) | End-to-end tests |
| --- | --- | --- |
| Clone mode | `internal/workspace`, `internal/cli`, `internal/sandbox` | `TestClone` (needs Git on the host; template `SANDPIT_E2E_GIT_TEMPLATE`) |
| Review mode | `internal/overlay`, `internal/review`, `internal/guestproto`, `internal/guest/agent`, `internal/vmm`, `internal/backend/gvisor`, `internal/backend/microvm`, `internal/sandbox`, `internal/server`, `internal/cli`, `pkg/client` | `TestReviewDiffApply`, `TestReviewConflict`, `TestReviewDiscard`, `TestReviewStopped`, `TestReviewRemove`; `TestKVMReviewOverlay` in `internal/backend/microvm` (needs `/dev/kvm`) |
| File event replay | `internal/fsevents`, `internal/guestproto`, `internal/guest/agent`, `internal/sandbox` | `TestFileEvents`, `TestFileEventsSettings` |
| Environment files and sandbox labels | `internal/envfile`, `internal/policy`, `internal/sandbox`, `internal/server`, `internal/cli` | `TestEnvFile`, `TestSandboxLabels` |
| Template save | `internal/overlay`, `internal/templates`, `internal/templates/savelayer`, `internal/agents`, `internal/guest/agent`, `internal/vmm`, `internal/backend/gvisor`, `internal/backend/microvm`, `internal/sandbox`, `internal/server`, `internal/cli` | `TestTemplateSave`, `TestTemplateSaveRunning`, `TestTemplateSaveReview`; `TestKVMExportVM` in `internal/backend/microvm` (needs `/dev/kvm`) |
| Move of a sandbox and template import | `internal/move`, `internal/templates`, `internal/backend/microvm`, `internal/sandbox`, `internal/server`, `pkg/client`, `internal/cli` | `TestMove`, `TestMoveDirect`, `TestMoveKeep`, `TestMoveKit`, `TestMoveMountless`, `TestMoveOverSSH`, `TestMoveOverTLS`, `TestMoveReviewPending`, `TestTemplateImport`, `TestTemplateImportErrors`, `TestTemplateImportRemote` |
| Checkpoints and forks | `internal/diskcopy`, `internal/gitsnap`, `internal/backend/gvisor`, `internal/backend/microvm`, `internal/vmm`, `internal/guestproto`, `internal/guest/agent`, `internal/review`, `internal/config`, `internal/sandbox`, `internal/server`, `pkg/client`, `internal/cli`, `internal/tui`, `desktop/internal/services` | `TestCheckpoint`, `TestCheckpointApply`, `TestCheckpointDaemonKill`, `TestFork`, `TestForkClone` |
| Tasks and pull requests | `internal/tasks`, `internal/workspace`, `internal/review`, `internal/sandbox`, `internal/config`, `internal/server`, `pkg/client`, `internal/cli`, `internal/tui` | None yet |

### Network and policy

| Feature | Unit tests (packages) | End-to-end tests |
| --- | --- | --- |
| Published ports | `internal/portfwd`, `internal/guestproto`, `internal/guest/agent`, `internal/sandbox`, `internal/server`, `internal/gateway`, `internal/cli` | `TestPortPublish`, `TestPortsDaemonRestart`, `TestPortPublishAddress` |
| Registry mirror | `internal/mirror`, `internal/gateway`, `internal/guest/agent`, `internal/sandbox`, `internal/daemon`, `internal/server`, `internal/cli` | `TestMirror`, `TestMirrorAllRegistries` |
| Organisation policy | `internal/orgpolicy`, `internal/policy`, `internal/config`, `internal/daemon`, `internal/sandbox`, `internal/server`, `internal/cli` | `TestOrg`, `TestOrgPolicy`, `TestOrgPolicyFailClosed`, `TestOrgApprovalsOff`, `TestOrgDecisionHook`, `TestOrgPrepareBundles`. They need `SANDPIT_E2E_ORG` and a test build of `bin/`. |
| Hooks | `internal/policy`, `internal/config`, `internal/daemon`, `internal/sandbox` | `TestHooks`, `TestHooksOnlyFromSettings` |
| Event sinks and OCSF | `internal/sinks`, `internal/ocsf`, `internal/events`, `internal/server`, `pkg/client`, `internal/cli` | `TestEventSinks`, `TestPolicyLogOCSF`, `TestSystemEventsOCSF`. The organisation subtest of `TestEventSinks` needs root. |

### Credentials

| Feature | Unit tests (packages) | End-to-end tests |
| --- | --- | --- |
| Bedrock (SigV4) and custom secrets | `internal/credentials`, `internal/server`, `internal/cli` | `TestAWSSigV4`, `TestCustomSecrets` |
| OAuth logins | `internal/oauth`, `internal/credentials`, `internal/agents`, `internal/hostopen`, `internal/secrets`, `internal/gateway`, `internal/guest/agent`, `internal/sandbox`, `internal/server`, `internal/cli` | `TestOAuthHostLogin`, `TestOAuthGuestLogin`, `TestOAuthCodexGuest`, `TestOAuthFilesAtStart`, `TestOAuthBrowserPolicy`, `TestOAuthGeminiGuest`, `TestOAuthGeminiHost`; `TestAgentOAuth` with `SANDPIT_E2E_AGENT_TEMPLATES` |
| Credential helpers and rate limits | `internal/credhelper`, `internal/credhelper/builtin`, `internal/secrets`, `internal/credentials`, `internal/config`, `internal/mcpgw`, `internal/gateway` | `TestCredentialHelper`, `TestCredentialHelperAWS` (needs `SANDPIT_E2E_MOTO`), `TestCredentialRateLimit` |
| SSH agent forwarding | `internal/sshagent`, `internal/approvals`, `internal/guest/agent`, `internal/sandbox`, `internal/cli` | `TestSSHAgent` |

### Agents, kits and MCP

| Feature | Unit tests (packages) | End-to-end tests |
| --- | --- | --- |
| Copilot CLI, OpenCode and Kiro CLI | `internal/agents`, `internal/credentials`, `templates` | `TestAgents`; `TestAgentSmoke` with `SANDPIT_E2E_AGENT_TEMPLATES` |
| Antigravity CLI, Cursor CLI, Factory Droid, Goose, Grok Build and Pi | `internal/agents`, `internal/credentials`, `internal/gateway`, `internal/sandbox`, `templates` | `TestAgents`; `TestAgentSmoke` with `SANDPIT_E2E_AGENT_TEMPLATES` |
| Docker Agent template | `internal/agents`, `templates` | `TestAgents`; `TestAgentSmoke` with `SANDPIT_E2E_AGENT_TEMPLATES` |
| Agent files (`sandpit agent`) | `internal/agentdef`, `internal/agentdef/agentapi`, `internal/guest/agent`, `internal/sandbox`, `internal/server`, `internal/cli` | `TestUserAgent`, `TestUserAgentBuildError`, `TestUserAgentOverride`, `TestUserAgentKit` |
| Model servers (`--provider`) and permission prompts (`--ask`) | `internal/modelserver`, `internal/agents`, `internal/agentdef`, `internal/config`, `internal/sandbox`, `internal/server`, `internal/envfile`, `internal/cli` | `TestModelServer`, `TestModelServerSettings`; `TestModelServerAgents` with `SANDPIT_E2E_AGENT_TEMPLATES` |
| Base templates | `templates`, `internal/templates`, `internal/templates/basedigests`, `internal/sandbox`, `internal/config`, `internal/cli` | `TestBaseTemplates` with `SANDPIT_E2E_BASE_TEMPLATES` |
| Kits | `internal/kits`, `internal/templates`, `internal/templates/layoutstage`, `internal/approvals`, `internal/credentials`, `internal/oauth`, `internal/portfwd`, `internal/sshagent`, `internal/hostopen`, `internal/guestproto`, `internal/guest/agent`, `internal/gateway`, `internal/sandbox`, `internal/server`, `internal/cli`, `test/kittck/adapter` | `TestKitPull`, `TestKitBuild`, `TestKitCreate`, `TestKitLifecycle`, `TestKitApproval`, `TestKitWidening`, `TestKitNetworkV1`, `TestKitNetworkV2`, `TestKitNetworkPhases`, `TestKitNetworkApproval`, `TestKitCredential`, `TestKitOAuth`, `TestKitDockerAuth`, `TestKitRegistry`, `TestKitClipboard`, `TestKitDockerd`, `TestKitDockerdNoEngine`, `TestKitConfine`, `TestKitHostPort`, `TestKitSSH`, `TestKitOpenURL`, `TestKitAutoRestart`, `TestKitSessions`, `TestKitSbx`, `TestKitContext`, `TestKitVolumes`; `TestKitTCK` with `SANDPIT_E2E_KIT_TCK=1` (see [The kit conformance suites](#the-kit-conformance-suites)) |
| MCP gateway | `internal/mcpdef`, `internal/mcpgw`, `internal/gateway`, `internal/credentials`, `internal/agents`, `internal/guest/agent`, `internal/sandbox`, `internal/server`, `internal/cli` | `TestMCPGatewayRemote`, `TestMCPGatewayFilterAndAuth`, `TestMCPGatewayStateful`, `TestMCPGatewayStdio`, `TestMCPPolicyMisuse`; `scripts/mcp-config-check.sh` (see [The MCP configuration check](ci.md#the-mcp-configuration-check)) |
| MCP server (`sandpit mcp serve`) | `internal/mcpserve`, `internal/agents`, `internal/cli` | `TestMCPServe`, `TestMCPServeHTTP` |

### Daemon and clients

| Feature | Unit tests (packages) | End-to-end tests |
| --- | --- | --- |
| Daemon settings, CPU use and the stop of the daemon | `internal/config`, `internal/daemon`, `internal/vmm`, `internal/sandbox`, `internal/server`, `pkg/client` | `TestDaemonSettings`, `TestSandboxCPUUsage`, `TestDaemonShutdownAPI` |
| Daemon user service | `internal/service`, `internal/cli` | `TestServiceE2E` in `internal/service` (see [Other tests on the host](#other-tests-on-the-host)) |
| Remote daemons, API tokens and scopes | `internal/tokens`, `internal/remotetls`, `internal/hostcreds`, `internal/daemon`, `internal/server`, `api`, `pkg/client`, `internal/cli` | `TestRemoteSSH`, `TestRemoteTLS`, `TestRemoteSocketNeedsToken`, `TestHostAddOverSSH`, `TestToken`, `TestTokenScopes`, `TestLocalToken`. The tests over SSH need `SANDPIT_E2E_SSHD`. |
| SSH endpoint and editors | `internal/editor`, `internal/guest/agent`, `internal/guestproto`, `internal/sandbox`, `internal/server`, `pkg/client`, `internal/cli` | `TestSSHEndpoint`, `TestEditorOpenSSH`, `TestEditorVSCodeServer` (needs `SANDPIT_E2E_VSCODE=1`) |
| Display | `internal/display`, `internal/guest/agent`, `internal/guestproto`, `internal/sandbox`, `internal/server`, `internal/orgpolicy`, `pkg/client`, `internal/cli`, `desktop/internal/bridge`, `desktop/internal/services` | `TestDisplay` (installs TigerVNC, so it needs a network); `TestDesktopDisplay`, `TestDesktopRealDisplay` (see [End-to-end tests of the desktop app](#end-to-end-tests-of-the-desktop-app)) |
| Terminal user interface | `internal/tui`, `internal/termmode`, `internal/termtext`, `internal/recordrule`, `internal/cli` | `TestTUI` |
| SDKs for TypeScript and Python | `sdk/typescript` and `sdk/python` (`make sdk-test`), `test/sdkfake` | `TestSDKTypeScript`, `TestSDKPython`, `TestSDKTypeScriptSSH`, `TestSDKPythonSSH`. They need npm and Python, and the tests over SSH need `SANDPIT_E2E_SSHD`. |
| First session with an agent: arguments of one run, `--prompt`, `--continue` and the agent configuration of the user | `internal/agents`, `internal/agentconfig`, `internal/guestproto`, `internal/guest/agent`, `internal/sandbox`, `internal/server`, `internal/cli`, `internal/tui` | `TestAgentSmokeTerminal` with `SANDPIT_E2E_AGENT_TEMPLATES` for `claude`, `codex`, `gemini` or `opencode` |
| Desktop app | All packages of `desktop/`, and the front end in `desktop/frontend` (Vitest and Playwright) | `TestDesktopNoSockets`, `TestDesktopTray`, `TestDesktopApproval`, `TestDesktopTerminal`, `TestDesktopNoFrames`, `TestDesktopScreens`, `TestDesktopKits`, `TestDesktopOrgPolicy`, `TestDesktopRealDaemon` (see [End-to-end tests of the desktop app](#end-to-end-tests-of-the-desktop-app)) |

### Run the end-to-end tests of a feature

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

Only CI boots the export VM and the review overlay of a microVM: the
`kvm-smoke` job of `guest.yml` runs the `TestKVM` tests of
`internal/backend/microvm` on x86-64 with `/dev/kvm`. These tests use the
variables of
[Unit tests with the real libkrun](#unit-tests-with-the-real-libkrun).

### The end-to-end tests on a Mac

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
  more than 10 % of the tests have no result. Read the result of this job, not
  the result of the run: GitHub shows the run as cancelled when a Mac stopped.

A self-hosted Mac runs all tests in one group.

## End-to-end tests of the desktop app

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
| `SANDPIT_E2E_REQUIRE` | Set it to `1` to make a missing Xvfb, `dbus-daemon`, `xdotool`, `xclip` or `runsc` a failure. |
| `SANDPIT_TEST_REQUIRE_DBUS` | Set it to `1` to make a missing `dbus-daemon` a failure in the tests of the private bus. |
| `SANDPIT_E2E_RUNSC`, `SANDPIT_E2E_UPSTREAM_CA`, `SANDPIT_E2E_TEMPLATE`, `SANDPIT_E2E_BIN` | The same as for the end-to-end tests. `TestDesktopRealDaemon` and `TestDesktopRealDisplay` use them. Without `SANDPIT_E2E_BIN`, the test builds `sandpit`, `sandpitd`, `sandpit-init` and `sandpit-vmm`. |

To run the tests as another user, compile them, build the programs into a
folder that the user can read, and run the test binary as that user:

```console
$ cd desktop && go test -c -tags desktope2e -o /tmp/desktop-e2e/e2e.test ./test/e2e
$ SANDPIT_DESKTOP_E2E_BIN=/tmp/desktop-e2e/bin SANDPIT_E2E_BIN=/tmp/e2e/bin /tmp/desktop-e2e/e2e.test -test.v -test.run TestDesktopRealDaemon
```

## Other tests on the host

These tests change a part of the host, so they do not run by default:

| Test | How to run it |
| --- | --- |
| `TestServiceE2E` in `internal/service` | Installs, starts, stops and removes the daemon as a per-user service (systemd on Linux, launchd on macOS). Run it as a normal user: `go test -tags servicee2e -run TestServiceE2E -v ./internal/service`. `SANDPIT_SERVICE_E2E_DAEMON` names a `sandpitd` to use. `SANDPIT_SERVICE_E2E_REQUIRE=1` makes a host with no service manager a failure. The `service-linux` job of `desktop.yml` runs it. |
| `TestRealKeychain` and `TestRealKeychainChunks` in `internal/secrets` | Use the real keychain of the user: the keychain of macOS or the Credential Manager of Windows, for example. Set `SANDPIT_TEST_KEYCHAIN=1`. The tests skip when there is no keychain. The `macos` and `windows` jobs of `ci.yml` run them. |

## Fuzz targets

Each parser of guest data and of other untrusted input has a fuzz target.
`make fuzz` runs all fuzz targets of the module and of the desktop module.
To fuzz the targets of some packages for a longer time, give the package
folders to `scripts/fuzz.sh`:

```console
$ FUZZTIME=1m scripts/fuzz.sh ./internal/guestproto ./internal/sshagent
```

When you add a fuzz target, also add it to the table of its module.
`TestFuzzTargetsAreListed` in `test/repofiles` compares the tables with the
code.

| Package | Fuzz targets |
| --- | --- |
| `internal/agentconfig` | `FuzzResolve` |
| `internal/agentdef` | `FuzzParse` |
| `internal/agents` | `FuzzWithLabels` |
| `internal/agentstate` | `FuzzCleanMessage`, `FuzzFilter`, `FuzzInputScanner`, `FuzzParseHook`, `FuzzTracker` |
| `internal/approvals` | `FuzzKitText`, `FuzzSignatureText` |
| `internal/audit` | `FuzzQuery` |
| `internal/backend/helperproc` | `FuzzCleanLogTail`, `FuzzParsePID`, `FuzzParseProcArgs` |
| `internal/backend/microvm` | `FuzzCleanLogTail`, `FuzzParseOpenVMMProbe`, `FuzzParseProbe`, `FuzzParseVZProbe` |
| `internal/backend/plugin` | `FuzzEndpointCheck`, `FuzzStatusFromProto` |
| `internal/backend/plugin/internal/gvisorplug` | `FuzzToBackendSpec` |
| `internal/ca` | `FuzzLeafHost` |
| `internal/cli` | `FuzzClean`, `FuzzEscapeTerminal`, `FuzzGitRemoteCommand`, `FuzzGitRemotePktLine`, `FuzzGitRemoteStderr`, `FuzzIsolationOutput`, `FuzzMaskWriter`, `FuzzNoteSequence`, `FuzzParseEnvFile`, `FuzzParseEnvLines`, `FuzzParseKitArg`, `FuzzSelectLayoutImage`, `FuzzSinkHeaderLines`, `FuzzStoreManifest`, `FuzzTokenCreateOutput`, `FuzzURLTarget` |
| `internal/config` | `FuzzRateLimit`, `FuzzSetKey`, `FuzzUnknownKeys` |
| `internal/credentials` | `FuzzBindingKey`, `FuzzDockerChallenge`, `FuzzDockerConfig`, `FuzzHostPattern`, `FuzzOpenSession`, `FuzzParseAWSSecret`, `FuzzPrepare`, `FuzzPrepareAWS`, `FuzzPrepareGuest`, `FuzzPrepareGuestCustom`, `FuzzPrepareOAuth`, `FuzzReplaceHeader`, `FuzzReplaceQuery`, `FuzzReplacer`, `FuzzScrubHost`, `FuzzServiceFromKit`, `FuzzSigV4Canonical` |
| `internal/credhelper` | `FuzzHelperOutput`, `FuzzParseGetOutput`, `FuzzParseListOutput`, `FuzzParseVersionOutput` |
| `internal/credhelper/builtin` | `FuzzParseCLIOutput`, `FuzzParseKey`, `FuzzParseRequest` |
| `internal/daemon` | `FuzzParseMacProxy`, `FuzzParseWinProxy` |
| `internal/daemonlog` | `FuzzFormatter` |
| `internal/devcontainer` | `FuzzRead` |
| `internal/display` | `FuzzDisplaySize`, `FuzzRFBHandshake` |
| `internal/editor` | `FuzzAlias`, `FuzzIncludeEdit`, `FuzzRenderConfig` |
| `internal/envfile` | `FuzzLoad`, `FuzzParseWithLocal` |
| `internal/fsevents` | `FuzzParseEvents`, `FuzzParseNotify`, `FuzzStreamEvent` |
| `internal/gateway` | `FuzzDNS`, `FuzzNarrowOnce` |
| `internal/gateway/netstack` | `FuzzClassify`, `FuzzDgramFrame`, `FuzzEchoRequest`, `FuzzReadDNSTCPMessage`, `FuzzStreamLink` |
| `internal/gateway/sniff` | `FuzzParseClientHello`, `FuzzParseHTTPHead`, `FuzzSniff` |
| `internal/gitsnap` | `FuzzParseCache`, `FuzzParseChanges` |
| `internal/gitsource` | `FuzzParse` |
| `internal/guest/agent` | `FuzzBrowserShimLine`, `FuzzBundle`, `FuzzConfineConfig`, `FuzzConversationContains`, `FuzzDiskBuildFrames`, `FuzzExtract`, `FuzzExtractEntries`, `FuzzKitHookResult`, `FuzzKitSessionArgs`, `FuzzMergeAgentFile`, `FuzzMergeAgentFileDefaults`, `FuzzMergeAgentFileUnder`, `FuzzParseCPUTime`, `FuzzParseProcNetTCP`, `FuzzParseTaskStat`, `FuzzResolveImageUser`, `FuzzRestartInfo`, `FuzzSSHPayload`, `FuzzSSHPeerInfo`, `FuzzSetGitIdentity`, `FuzzSetTOMLKeys`, `FuzzTOMLDefaults`, `FuzzTOMLTableGuard` |
| `internal/guest/runcwrap` | `FuzzEditSpec`, `FuzzParseArgs` |
| `internal/guestproto` | `FuzzAgentConfig`, `FuzzBootConfig`, `FuzzBrowserOpen`, `FuzzCleanReviewPath`, `FuzzCopyLayerStream`, `FuzzFSAck`, `FuzzFSBatch`, `FuzzForwardFrames`, `FuzzKitClipboardRequest`, `FuzzKitConfigValidate`, `FuzzReadAgentState`, `FuzzReadNetFrame`, `FuzzReadPortList`, `FuzzReadReviewBatch`, `FuzzReadReviewPrune`, `FuzzReadTyped`, `FuzzRemoveKitProfile`, `FuzzReviewSync`, `FuzzSSHServe`, `FuzzSpliceKitProfile`, `FuzzValidateSeeds` |
| `internal/helperproto` | `FuzzReadJSON` |
| `internal/history` | `FuzzParse` |
| `internal/hostcreds` | `FuzzParseHostsFile` |
| `internal/hostopen` | `FuzzParseKitURL` |
| `internal/kits` | `FuzzCommentDescriptor`, `FuzzGrantStore`, `FuzzKitDescriptor`, `FuzzKitPlan`, `FuzzKitState`, `FuzzParseRef` |
| `internal/mcpdef` | `FuzzParseMCPFile` |
| `internal/mcpgw` | `FuzzOAuthAnswer`, `FuzzOAuthChallenge`, `FuzzOAuthMetadata`, `FuzzOAuthRecord`, `FuzzRedactResult`, `FuzzRoutePath`, `FuzzSanitizeTools`, `FuzzSessionID`, `FuzzStdioFrames` |
| `internal/mcpserve` | `FuzzExecOutputRing`, `FuzzHTTPGuard`, `FuzzLoopbackListenAddr`, `FuzzMessageLines`, `FuzzParseTokenFile`, `FuzzReadOneFileTar` |
| `internal/mirror` | `FuzzManifestCheck`, `FuzzParseRequest` |
| `internal/modelserver` | `FuzzParse`, `FuzzParseModels` |
| `internal/move` | `FuzzDiskExtent`, `FuzzManifest`, `FuzzReadBundle` |
| `internal/oauth` | `FuzzCallbackQuery`, `FuzzCredentialFile`, `FuzzDeviceAnswer`, `FuzzKitSwap`, `FuzzKitTokenResponse`, `FuzzManualCode`, `FuzzManualCodeOnly`, `FuzzMatchAuthorize`, `FuzzParseBrowserURL`, `FuzzParseToken`, `FuzzParseTokenRequest`, `FuzzParseTokenResponse`, `FuzzPlaceholderJWT`, `FuzzProxyRoundTrip` |
| `internal/ocsf` | `FuzzFromAudit`, `FuzzFromEvent` |
| `internal/orgpolicy` | `FuzzParseDocument`, `FuzzParsePublicKey`, `FuzzVerifyBundle` |
| `internal/osc52` | `FuzzFilter` |
| `internal/overlay` | `FuzzOverlayWalk`, `FuzzWriteLayer` |
| `internal/policy` | `FuzzDecide`, `FuzzDecideOrg`, `FuzzDestMatcher`, `FuzzParseFile`, `FuzzParsePattern`, `FuzzPathPattern` |
| `internal/portfwd` | `FuzzMappingJSON`, `FuzzParseHostIP`, `FuzzParseSpec`, `FuzzReverseFrame` |
| `internal/recordrule` | `FuzzRule` |
| `internal/registrymap` | `FuzzParse` |
| `internal/remotetls` | `FuzzParseClientBundle` |
| `internal/review` | `FuzzApplyRequest`, `FuzzBinaryPatch`, `FuzzCommitParents`, `FuzzCompare`, `FuzzIgnore`, `FuzzIndexPaths`, `FuzzMergeText`, `FuzzParseGitDiff`, `FuzzQuotePath`, `FuzzReadGuestTar`, `FuzzRecord`, `FuzzUnified` |
| `internal/sandbox` | `FuzzBuildOutput`, `FuzzCheckGuestPath`, `FuzzCheckImport`, `FuzzCleanText`, `FuzzForwardErrorText`, `FuzzGitIdentitySource`, `FuzzGuestLimited`, `FuzzHelperFrames`, `FuzzImportArchive`, `FuzzImportBundle`, `FuzzImportLayout`, `FuzzKitSummary`, `FuzzLabelKey`, `FuzzMovedRef`, `FuzzParseCloneRange`, `FuzzParseExecID`, `FuzzParseJournal`, `FuzzParseState`, `FuzzParseStatePorts`, `FuzzPlanKits`, `FuzzPlausibleBranch`, `FuzzProbeParser`, `FuzzReadBrowserOpen`, `FuzzReadExecOutput`, `FuzzReadKitState`, `FuzzReadLoose`, `FuzzReadManifest`, `FuzzReadScriptOutput`, `FuzzRedactText`, `FuzzReviewState`, `FuzzSSHAgentConn`, `FuzzSanitizeName`, `FuzzSaveExcludes`, `FuzzTagsParser`, `FuzzValidateName`, `FuzzVolumeName`, `FuzzWorkAnswer` |
| `internal/scrub` | `FuzzSecrets`, `FuzzText` |
| `internal/secrets` | `FuzzChunkHeader`, `FuzzHelperRefs` |
| `internal/server` | `FuzzBearer`, `FuzzCheckClientFrame`, `FuzzDecodeJSON`, `FuzzParseCheck`, `FuzzParseExit`, `FuzzPutCustomSecret` |
| `internal/service` | `FuzzSystemdUnit` |
| `internal/shellquote` | `FuzzPosixWord` |
| `internal/signing` | `FuzzVerify` |
| `internal/sinks` | `FuzzOTLPRecord`, `FuzzSinkEndpoint`, `FuzzSyslogFrame` |
| `internal/skills` | `FuzzParseHead`, `FuzzPut` |
| `internal/sshagent` | `FuzzAgentFrame`, `FuzzBoundedSign`, `FuzzKnownHosts`, `FuzzParseSignData`, `FuzzSessionBind` |
| `internal/tasks` | `FuzzOverlap` |
| `internal/templates` | `FuzzKitManifest` |
| `internal/templates/agentlayer` | `FuzzArchive` |
| `internal/templates/agentversions` | `FuzzChecksum`, `FuzzGitHubRelease`, `FuzzManifest`, `FuzzRecord` |
| `internal/templates/layoutstage` | `FuzzStageLayout` |
| `internal/templates/savelayer` | `FuzzFilter`, `FuzzImageScanner`, `FuzzScanner` |
| `internal/templates/unpack` | `FuzzCleanName`, `FuzzTar` |
| `internal/termenv` | `FuzzParse` |
| `internal/termlog` | `FuzzRecorder` |
| `internal/termmode` | `FuzzTracker` |
| `internal/termtext` | `FuzzClean` |
| `internal/tokens` | `FuzzLoadTokens`, `FuzzParseToken` |
| `internal/tui` | `FuzzReadPatch` |
| `internal/update` | `FuzzParseChecksums`, `FuzzParseVersion`, `FuzzUnpack`, `FuzzVerifySignature` |
| `internal/usage` | `FuzzReader` |
| `internal/userns` | `FuzzFreeRange`, `FuzzParseSubIDs` |
| `internal/vmm` | `FuzzLineLog`, `FuzzParseCPUStat`, `FuzzParseCgroupBytes`, `FuzzParseMemoryStat`, `FuzzParseProcCgroup`, `FuzzParseProcStatTimes`, `FuzzParsePss`, `FuzzParseRunscState`, `FuzzParseStatPPID`, `FuzzReviewGetPaths` |
| `internal/vmm/openvmm` | `FuzzParseHybridOK` |
| `internal/vmm/vmmconf` | `FuzzParseStopInfo` |
| `internal/vmm/vmspec` | `FuzzParse` |
| `internal/vmm/vz` | `FuzzLineLog` |
| `internal/workspace` | `FuzzCompareHostFile`, `FuzzDangerousKeys`, `FuzzEditGitConfig`, `FuzzParseLFSPointer`, `FuzzParserMatchesGit`, `FuzzPublicRemoteURL`, `FuzzReadBundle` |
| `pkg/client` | `FuzzCheckWindowsName`, `FuzzDetacher`, `FuzzExtractTar`, `FuzzExtractTarEntries`, `FuzzOCSFStream`, `FuzzParseHost`, `FuzzParseTLSBundle`, `FuzzSSEReader` |
| `pkg/driverplugin` | `FuzzReplyFromProto`, `FuzzSpecFromProto` |
| `test/kittck/adapter` | `FuzzAdapterArgs` |

The packages in `desktop/` are in the desktop module. To fuzz one of them,
run `go test -C desktop`, for example:

```console
$ go test -C desktop -run '^$' -fuzz '^FuzzParseOpen$' -fuzztime 30s ./internal/bridge
```

| Package | Fuzz targets |
| --- | --- |
| `desktop/internal/bridge` | `FuzzDecodeClientFrame`, `FuzzDecodeDisplayFrame`, `FuzzParseDisplayOpen`, `FuzzParseOpen` |
| `desktop/internal/doctor` | `FuzzParseDoctor` |
| `desktop/internal/logs` | `FuzzParseLogLine` |
| `desktop/internal/notify` | `FuzzNotifyText` |
| `desktop/internal/opener` | `FuzzEditorURI` |
| `desktop/internal/recent` | `FuzzParse` |
| `desktop/internal/security` | `FuzzParseRuntimeCall` |
| `desktop/internal/services` | `FuzzCLIError`, `FuzzKitApprovalText`, `FuzzMcpText`, `FuzzOrgSinkText`, `FuzzPlainLog`, `FuzzReadTranscript`, `FuzzSinkHeaders` |
| `desktop/internal/update` | `FuzzCheckRelease`, `FuzzParseManifest` |

## The kit conformance suites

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
[docs/kits.md](../kits.md#conformance) tells how the adapter works and
how to add a waiver.

## Benchmarks

The benchmarks are in `test/e2e/bench_test.go`, with the build tags `e2e`
and `bench`. They measure the start, the stop and the removal of a sandbox,
exec and its output, file operations, the time until the guest sees a
change of the host, the replay of host file events, new connections,
downloads and uploads, the import of an image, and memory, on one backend.
They use the end-to-end harness, so
they need the same tools and variables as the end-to-end tests.
[docs/design/benchmark.md](../design/benchmark.md) gives the method and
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

To check a result file against hard limits, run `make bench-check` with the
same variables. The limits are far above the noise. They find a change of
the order of magnitude, for example a stop that waits for a timeout. See
[Hard limits](../design/benchmark.md#hard-limits).

The file workload is `test/e2e/testdata/fsbench`. The benchmarks also run
it on the host, for the host baseline. On a host that is not Linux, they
build it for the host with `go`. On gVisor, run the benchmarks as root to
measure the memory with the cgroup of each sandbox (see
[Memory measurement](../design/benchmark.md#memory-measurement)).

Before the first result, the benchmarks write configuration lines, for
example `sandpit-backend: gvisor`. To compare two result files, give both
files to `benchstat` (from `golang.org/x/perf`). To compare two backends,
put the backends in the columns:

```console
$ benchstat -table "" -col sandpit-backend gvisor-host.txt libkrun-host.txt
```
