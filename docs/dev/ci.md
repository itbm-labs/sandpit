# Continuous integration

This page is for contributors and maintainers. It tells what each GitHub
workflow of the repository does, how to run some jobs by hand, and which
repository variables and secrets the jobs read. It also explains two
checks that compare Sandpit with the newest versions of the agents.

## The jobs

The workflows are in `.github/workflows`. The actions are pinned to full
commit SHAs.

| Workflow | Job | What it does |
| --- | --- | --- |
| `ci.yml` | Format, vet and generated code | `make fmt`, `make vet`, `make vet-windows`, `make staticcheck` and `make actionlint`, then `make generate` with a check that the committed files did not change. |
| `ci.yml` | Plug-in protocol and its generated code | `make generate-proto` with a check that the files in `pkg/driverplugin` did not change. |
| `ci.yml` | Unit tests (race) | `make test` with `SANDPIT_TEST_REQUIRE_IPV6=1`. The page of the job has a table with the coverage of each package by its own unit tests. The job installs the OpenSSH client and `uidmap`, and turns off the AppArmor restriction of user namespaces, so that the tests of the rootless mode run. |
| `ci.yml` | Fuzz (short, 1/4 to 4/4) | `make fuzz FUZZTIME=10s`, in four parts at the same time. `FUZZSHARD` selects the part. |
| `ci.yml` | Build | `make build` for amd64 and arm64 (with the cross compiler). It checks the architecture of each binary and the `git-remote-sandpit` link. |
| `ci.yml` | macOS (vz backend) | On an Apple-silicon macOS runner: `go vet` with and without cgo, the build of the macOS programs, an ad hoc signature of `sandpit-vmm` with a check of the entitlement, the probe of the helper, and the unit tests of the macOS code with the race detector. `TestRealKeychain` and `TestRealKeychainChunks` run against the login keychain of the runner. Then all unit tests run, with no race detector. The job cannot boot a VM. |
| `ci.yml` | macOS (Intel, unit tests) | The build of the macOS programs and all unit tests on an Intel runner. The job is new: in a pull request, its failure does not fail the run. |
| `ci.yml` | Windows | On `windows-latest` (amd64) and `windows-11-arm` (arm64), with `CGO_ENABLED=0`: `go vet`, the build of the Windows programs with a check of the architecture, all unit tests (no race detector), and `TestRealKeychain` and `TestRealKeychainChunks` against the Credential Manager. A failure of a test in `test/testrun/windows-failures.txt` does not fail the job. `sandpit doctor` also runs, but its result does not fail the job. The job cannot boot a VM. |
| `ci.yml` | End-to-end tests (gVisor, 1 to 3 of 3) | The end-to-end tests in three shards at the same time: `make e2e` as a normal user (rootless), with `SANDPIT_E2E_REQUIRE=1` and `SANDPIT_TEST_REQUIRE_IPV6=1`. The job builds `bin/` and the tests with the tag `e2e`, and root writes the organisation policy bundles to `/opt/sandpit-e2e-org`. Before that, it removes the write access of other users to `/opt`, because the owner check of the bundles refuses a folder that others can write to. It sets `SANDPIT_E2E_ORG=1` and `SANDPIT_E2E_MOTO=1`, with moto and the AWS CLI in a virtual environment. It leaves out the tests of the `remote` and `sdk` jobs. Then the first shard runs `TestOrg` and `TestEventSinks` as root. |
| `ci.yml` | End-to-end tests (gVisor) | The result of the three shards: the failed tests, the time of each shard and the slowest tests. It fails when a shard failed or when a test has no result. |
| `ci.yml` | End-to-end tests (remote daemons and move) | The tests of `REMOTE_E2E_TESTS` (`TestRemote`, `TestHostAddOverSSH`, `TestToken`, `TestTemplateImportRemote` and `TestMove`) as a normal user, with the OpenSSH client and server and `SANDPIT_E2E_SSHD=/usr/sbin/sshd`. |
| `ci.yml` | SDKs (TypeScript and Python) | `make sdk-check`, then the end-to-end tests of the SDKs (`SDK_E2E_TESTS`, `^TestSDK`) as a normal user, over the local socket and over SSH. |
| `ci.yml` | SDKs on macOS | `make sdk-check` on an Apple-silicon runner. It has no end-to-end tests. |
| `ci.yml` | SDKs on Windows | The TypeScript type check and lint, ruff and mypy. The unit tests of the SDKs also run, but their result does not fail the job, because the fake daemon has no named pipe. |
| `ci.yml` | Guest artefacts | Calls `guest.yml`, so that a change of `packaging/guest` is tested in the same run. |
| `ci.yml` | End-to-end tests (libkrun, 1 to 4 of 4) | The whole end-to-end suite in four shards at the same time, with `SANDPIT_E2E_BACKEND=libkrun` on `ubuntu-26.04` with `/dev/kvm`, with the amd64 guest artefacts in `/usr/lib/sandpit`. It also installs `runsc`, `uidmap` and subordinate IDs, because `sandpit doctor` checks them. It leaves out the end-to-end tests of the SDKs. The test timeout of a shard is 45 minutes. |
| `ci.yml` | End-to-end tests (libkrun) | The result of the four shards. |
| `guest.yml` | Build | Builds the guest artefacts for amd64 and arm64 with the scripts in `packaging/guest`, or gets them from the cache. The cache key is a hash of the inputs. |
| `guest.yml` | KVM smoke test (amd64) | Boots the guest kernel in the libkrun helper (`TestKVMSmoke` and the real-library tests of `internal/vmm`). Then it boots sandboxes in the microVM driver: the `TestKVM` tests of `internal/backend/microvm`, for example the review overlay (`TestKVMReviewOverlay`) and the export VM (`TestKVMExportVM`). It shows the seccomp and Landlock records of the jail. |
| `e2e-vz.yml` | Programs for macOS, Round 1 to Round 4, End-to-end tests (vz) | Pushes to `main` and pull requests that change the vz backend or its packaging: the end-to-end tests with `SANDPIT_E2E_BACKEND=vz` on Intel macOS runners of GitHub (`macos-15-intel`). It leaves out the end-to-end tests of the SDKs. The first job builds the programs. Each round (`e2e-vz-round.yml`) runs the tests that have no result yet in small groups, one group on each Mac. The last job reads all results: see [The end-to-end tests on a Mac](testing.md#the-end-to-end-tests-on-a-mac). On a manual run, the input `run` is a `-run` pattern, and the input `runner` selects the runner. For Apple silicon, select `self-hosted`: a Mac with the labels `self-hosted`, `macOS` and `ARM64`. At the end, each job stops the programs of the run that still run, because the helper of a sandbox keeps running when the daemon stops. A pull request never uses the self-hosted runner. |
| `bench.yml` | Benchmarks | Each week and on a manual run: `make bench` on gVisor and on libkrun. It never runs for a pull request. See [Benchmarks](testing.md#benchmarks). |
| `templates.yml` | Build all templates (amd64 and arm64) | Pull requests only: builds the three base templates and all agent templates with `templates/docker-bake.hcl`, for each architecture on its own runner. It pushes no image. |
| `templates.yml` | Test the base templates | On all events: builds the base templates for amd64 to Docker archives, and runs `TestBaseTemplates` on them. |
| `templates.yml` | Build base (amd64 and arm64) | On `main`, each week and on a manual run, after the test of the base templates: builds the base templates for each architecture on its own runner, and pushes them with no tag. When the repository cannot push to the registry (see `GHCR_TOKEN` in [Repository variables and secrets](#repository-variables-and-secrets)), the job only builds the templates and shows a warning. |
| `templates.yml` | Publish base | After the base job, when it pushed the images: makes one image index of the two architectures for each base template, gives it the tags, and signs it. The summary of the run shows the sizes. |
| `templates.yml` | Check `<template>` (amd64 and arm64) | After the base jobs: builds each agent template, for each architecture on its own runner, on the digest of the new docker image, the default base template, or on a docker image that it builds itself when the base job pushed no image. It pushes no image. |
| `templates.yml` | Check the pinned checksums | Pull requests only: `make agent-pins AGENT_PINS_FLAGS=-check`. |
| `templates.yml` | Smoke test `<template>` | On all events: builds each agent template for amd64 to a Docker archive. It compares the image with the layer that the daemon makes (`TestDockerfileImage`), and runs `TestAgentSmoke`, `TestAgentSmokeTerminal`, `TestAgentOAuth` and `TestModelServerAgents` on the image. A pull request that changes `internal/agents` also starts this workflow. |
| `agents-latest.yml` | OAuth drift check | Each week and on a manual run: `scripts/oauth-drift.sh --latest`. See [The OAuth drift check](#the-oauth-drift-check). The repository variable `SANDPIT_AGENTS_LATEST=true` turns the workflow on. |
| `agents-latest.yml` | MCP configuration check (latest) | `scripts/mcp-config-check.sh --latest`. See [The MCP configuration check](#the-mcp-configuration-check). |
| `agents-latest.yml` | Smoke test `<template>` (latest) | Builds the templates `claude-code`, `codex`, `gemini`, `opencode` and `docker-agent` with the latest version of the agent, and runs `TestAgentSmoke`, `TestAgentSmokeTerminal`, `TestAgentOAuth` and `TestModelServerAgents` on them. It pushes no image. |
| `agents-latest.yml` | Pull request with the tested versions | When the drift check and the MCP check passed: `scripts/raise-agent-pins.sh` writes the versions that passed the smoke test into `templates/*/Dockerfile` and updates their checksums. Then the job opens a pull request, or changes the open one. GitHub starts no checks for it: close the pull request and open it again. The job needs the setting **Allow GitHub Actions to create and approve pull requests**. |
| `e2e-openvmm.yml` | Guest artefacts, `openvmm.exe` (amd64) | Calls `guest.yml`, and builds `openvmm.exe` on a GitHub Windows runner with `packaging/windows/build-openvmm.ps1`, or gets it from the cache. |
| `e2e-openvmm.yml` | End-to-end tests (openvmm) | Each night and on a manual run (with an optional `-run` pattern): the probe of the openvmm backend, then the end-to-end tests with `SANDPIT_E2E_BACKEND=openvmm` on a self-hosted runner with the labels `self-hosted`, `Windows` and `X64` and the Windows Hypervisor Platform. The runner runs as a standard user. The repository variable `SANDPIT_E2E_WINDOWS=true` turns the job on. It never runs for a pull request. |
| `desktop.yml` | Desktop unit tests (no GTK) | `go vet`, the unit tests (race) and the fuzz targets of the desktop packages that do not need Wails. |
| `desktop.yml` | Desktop front end | `npm ci --ignore-scripts`, `npm audit` (information only), ESLint, the TypeScript check, Vitest, the build, and the Playwright tests against the mock build of the front end. |
| `desktop.yml` | Desktop bindings are up to date | `make desktop-bindings` must give no change in `desktop/frontend/src/bindings`. |
| `desktop.yml` | Desktop app on Linux (GTK 4) | On Ubuntu 24.04: the tests of the Wails packages, a release build with a test release key (`make desktop-check-release`), the `.deb`, `.rpm` and tarballs with an update manifest, an install of the `.deb`, and `make desktop-e2e` against a rootless gVisor daemon. |
| `desktop.yml` | Desktop app on macOS (arm64 and amd64) | On an Apple silicon runner and on an Intel runner: the unit tests, a release build, the macOS tarball (`packaging/macos/build-tarball.sh`), and `Sandpit.app` and its disk image. The signatures are ad hoc, and the guest files are placeholders. |
| `desktop.yml` | Desktop app on Windows | The unit tests, a release build, an MSI with placeholder files for `openvmm.exe` and the guest files, an install of the MSI, and `sandpit-desktop.exe --version` from the installed files. |
| `desktop.yml` | Daemon user service on Linux (systemd) | `TestServiceE2E` with the systemd user manager of the runner user. |
| `kits.yml` | Kit runtime suite (gVisor, `<part>`) | Each week and on a manual run: `make kit-tck` in four parts at the same time, then an upload of each report. Each part claims some of the capability types (`SANDPIT_KIT_TCK_CLAIM`), because a run of all types takes longer than a hosted runner permits. A failed check that `test/kittck/adapter/waivers.txt` does not name fails the job. See [The kit conformance suites](testing.md#the-kit-conformance-suites). |
| `kits.yml` | Kit runtime suite (all parts) | `scripts/kit-tck.sh parts` on the reports of the parts. It fails when no part ran a check. |
| `kits.yml` | Kit validator suite | `make kit-tck-validate`. The example kits build on images of dhi.io. Without the secrets `DHI_USERNAME` and `DHI_TOKEN`, the job validates the test kits only. |
| `kits.yml` | Kit runtime suite (libkrun) | Only on a manual run: `make kit-tck` with `SANDPIT_E2E_BACKEND=libkrun` on a self-hosted runner with the labels `self-hosted`, `Linux` and `X64` and `/dev/kvm`. |
| `kits.yml` | Kit specification drift check | `scripts/kit-tck.sh drift`. It fails when a new version of the kit specification module is out. |
| `helpers-latest.yml` | Helpers against the latest tools | Each week and on a manual run: installs the latest `op`, `vault`, `aws`, `gcloud` and `az`, and moto. Then it runs the `TestLatest` tests of `internal/credhelper/builtin`. The unit tests of each pull request use fixtures in `internal/credhelper/builtin/testdata`. |
| `ocsf-drift.yml` | OCSF schema drift check | Each week and on a manual run: `TestOCSFSchemaDrift` in `internal/ocsf` compares the copy of the OCSF schema in `internal/ocsf/testdata` with schema.ocsf.io. |
| `security.yml` | CodeQL (`<language>`) | CodeQL on the Go code (the root module and the desktop module), the TypeScript and JavaScript code, the Python code and the workflows. The results are on the **Security** tab of the repository. |
| `security.yml` | Known vulnerabilities (govulncheck) | `make vulncheck`. It fails when the code can call a function with a known vulnerability. |
| `security.yml` | Dependency review | Pull requests only: it fails when the pull request adds a dependency with a known vulnerability. |
| `security.yml` | OpenSSF Scorecard | Weekly and manual runs on `main` only: the checks of [OpenSSF Scorecard](https://scorecard.dev/). The results are on the **Security** tab. The job does not publish them. |
| `dco.yml` | Sign-off of the commits | Pull requests only: `scripts/dco-check.sh` looks for commits with no `Signed-off-by` line of their author or committer. It skips merge commits and the commits of Dependabot. See [Sign your commits](../../CONTRIBUTING.md#sign-your-commits). |
| `docs.yml` | Build and check the site | The tests of the scripts in `website/`, then `make docs-site`: it builds the documentation site with warnings as errors, and checks all internal links and anchors. |
| `docs.yml` | Links to other sites | Each week and on a manual run: opens the links to other sites, and writes a report to the page of the run. A dead link does not fail the job. |
| `docs.yml` | Publish the site on GitHub Pages | On `main` only. The repository variable `SANDPIT_DOCS_SITE=true` turns the job on. See [Turn on the documentation site](releasing.md#turn-on-the-documentation-site). |
| `release-dry-run.yml` | GoReleaser (first, second and earlier) | Each week, on a manual run, and when a file of the release changes: `scripts/release-dry-run.sh` in the container of the release job, with the real guest artefacts. It publishes and signs nothing. The build `earlier` has a lower version. |
| `release-dry-run.yml` | Reproducible builds | `scripts/release-compare.sh` on the files of the two builds. |
| `release-dry-run.yml` | Packages (amd64 and arm64) | `scripts/test-packages.sh` for Ubuntu 22.04, 24.04 and 26.04, Debian 12 and 13, Fedora and Rocky Linux 9: it installs the package, starts the daemon as a normal user, and runs `sandpit doctor --json` and one gVisor sandbox. While the sandbox runs, it goes back to the earlier version and upgrades again. |
| `release-dry-run.yml` | Package repositories | The tests of `test/repofiles/packagerepo_test.go` with a new key: `apt` and `dnf` install from a local server that sends the redirects of GitHub. |
| `release.yml` | Changelog, documentation and tests, guest artefacts, macOS tarballs, `openvmm.exe`, Windows installers, desktop packages, digests of the base templates, GoReleaser, build provenance, update manifests, SDK packages, Homebrew formula, dnf repository, AUR package | See [Releases](releasing.md). |

### When the workflows run

`guest.yml` also runs when `internal/vmm`, `internal/backend/microvm`,
`internal/guestproto` or `internal/guest/agent` changes, for the KVM smoke
test. `templates.yml` runs when `templates/` changes. It builds for Arm64 on
Arm64 runners, because Node.js crashes at times in the emulation of QEMU. All
end-to-end jobs on Linux set `SANDPIT_TEST_REQUIRE_IPV6=1`. `desktop.yml` runs
when the desktop app, or the Go code or packaging that it uses, changes.
`docs.yml` runs when `docs/`, `website/` or the `Makefile` changes, and each
week for the links to other sites. `security.yml` runs when source code, a
package file, a workflow or the
`Makefile` changes, and each week. The weekly run finds the
vulnerabilities that become known when the code does not change. The
jobs of `kits.yml`, `helpers-latest.yml` and `ocsf-drift.yml` need a
repository variable (see
[Repository variables and secrets](#repository-variables-and-secrets)).
The other weekly workflows never run for a pull request.

## Run some jobs by hand

A push and a pull request always run every job of `ci.yml`. For a manual
run, the input `jobs` selects the jobs: `all` (the default), or a list of
job IDs with spaces between them. Use it while you fix one platform:

```console
$ gh workflow run ci.yml --ref my-branch -f jobs="windows macos"
```

The input `e2e_run` is a `go test -run` pattern for the jobs `e2e` and
`e2e-libkrun`. Such a run has one shard. Use the input to repeat only some of
the end-to-end tests:

```console
$ gh workflow run ci.yml --ref my-branch -f jobs="e2e-libkrun" \
    -f e2e_run='^TestWorkspace'
```

The job IDs are `lint`, `proto-check`, `test`, `fuzz`, `build`, `macos`,
`macos-intel`, `windows`, `e2e`, `remote`, `sdk`, `sdk-macos`, `sdk-windows`,
`guest` and `e2e-libkrun`. `e2e` and `e2e-libkrun` also run their shards, and
`e2e-libkrun` also runs `guest`. A name that is not a job ID selects no job.

For a branch protection rule, use the names `End-to-end tests (gVisor)` and
`End-to-end tests (libkrun)`. They do not change with the number of shards.

## Repository variables and secrets

These repository variables and secrets turn on jobs or give them keys:

| Name | Kind | Use |
| --- | --- | --- |
| `SANDPIT_AGENTS_LATEST` | Variable | `true` turns on `agents-latest.yml`. |
| `GHCR_TOKEN` | Secret | A token with the `write:packages` scope, for the push of the base templates to `TEMPLATE_REGISTRY`. The workflow does not use it when the registry is in `ghcr.io/<owner of the repository>`. |
| `GHCR_USER` | Variable | The user name of `GHCR_TOKEN`. The workflow uses it only with that token. |
| `TEMPLATE_REGISTRY` | Variable | The registry of the base templates. The default is `ghcr.io/itbm-labs/sandpit`. |
| `SANDPIT_CI_KITS` | Variable | `true` turns on the jobs of `kits.yml`. |
| `SANDPIT_HELPERS_LATEST` | Variable | `true` turns on `helpers-latest.yml`. |
| `SANDPIT_OCSF_DRIFT` | Variable | `true` turns on `ocsf-drift.yml`. |
| `SANDPIT_DOCS_SITE` | Variable | `true` turns on the job of `docs.yml` that publishes the documentation site. Turn on GitHub Pages first. See [Turn on the documentation site](releasing.md#turn-on-the-documentation-site). |
| `DHI_USERNAME`, `DHI_TOKEN` | Secrets | The login of dhi.io for the example kits of the kit validator suite. Without them, the job validates the test kits only. |
| `SANDPIT_E2E_WINDOWS` | Variable | `true` turns on the end-to-end job of `e2e-openvmm.yml`. Set it only when each self-hosted Windows x64 runner has the Windows Hypervisor Platform. |
| `SANDPIT_RELEASE_DARWIN` | Variable | `true` turns on the macOS tarballs and the Homebrew formula of `release.yml`. The disk images of the desktop app also need it. Set it only after `e2e-vz.yml` passes on the Intel runners of GitHub. |
| `SANDPIT_HOMEBREW_TAP` | Variable | The GitHub repository of the Homebrew tap, in the form `OWNER/homebrew-NAME`. See [Turn on the Homebrew tap](releasing.md#turn-on-the-homebrew-tap). |
| `SANDPIT_HOMEBREW_TAP_TOKEN` | Secret | A token that can write to the repository of the tap. Without the variable and the token, `release.yml` pushes the formula to no tap. |
| `SANDPIT_RELEASE_WINDOWS` | Variable | `true` turns on the jobs `openvmm` and `windows` of `release.yml`. |
| `SANDPIT_RELEASE_DESKTOP` | Variable | `true` turns on the desktop jobs of `release.yml`. |
| `SANDPIT_RELEASE_SDK` | Variable | `true` turns on the SDK jobs of `release.yml`. See [Releases](releasing.md). |
| `SANDPIT_RELEASE_KEY` | Secret | The OpenSSH key that signs `checksums.txt` of a release. The installer and `sandpit upgrade` check this signature. See [The release key](releasing.md#the-release-key). |
| `SANDPIT_PACKAGE_KEY` | Secret | The OpenPGP key that signs the `.rpm` packages and the apt and dnf repositories. Without it, a release has no repositories. See [Turn on the package repositories](releasing.md#turn-on-the-package-repositories). |
| `SANDPIT_AUR_KEY` | Secret | The SSH key of the AUR account. Without it, `release.yml` pushes nothing to the AUR. See [Turn on the AUR package](releasing.md#turn-on-the-aur-package). |
| `SANDPIT_UPDATE_PUBLIC_KEY` | Variable | The public release key of the updater of the desktop app (the output of `sandpit-update-manifest public-key`). Without it, the released apps never look for updates. |
| `SANDPIT_UPDATE_KEY` | Secret | The ed25519 private release key in the PKCS#8 PEM form. Only the job `desktop-update-manifest` gets it. |
| `SANDPIT_WINDOWS_CERT_PFX`, `SANDPIT_WINDOWS_CERT_PASSWORD` | Secrets | The Authenticode certificate (a PFX file in base64) and its password. Without them, the Windows files have no signature. |
| `SANDPIT_WINDOWS_TIMESTAMP_URL` | Variable | Another time-stamp service for the Authenticode signature. The default is `http://timestamp.digicert.com`. |

## The test runner of the CI

`ci.yml` runs the Go tests with `test/testrun`. It runs `go test`, and writes
the failed tests with their first errors at the end of the log and on the page
of the job. It never runs a failed test again. You can use it too:

```console
$ make test GO_TEST='go run ./test/testrun run --'
```

When an end-to-end test fails, the job keeps these logs in an artefact for 7
days: `e2e-gvisor-logs-<shard>`, `e2e-libkrun-logs-<shard>`, `e2e-remote-logs`
or `e2e-sdk-logs`. Each failed test has a folder with the logs of its daemons
and of its helpers. `scripts/e2e-logs.sh` adds the logs of a test program that
the time limit stopped.

`test/e2e/times.txt` has the time of each end-to-end test, so that each shard
needs about the same time. A test that is not in the file counts as a usual
test, so a new test needs no line. When one shard takes much longer than the
others, update the file with the results of a run on `main`:

```console
$ gh run download <run ID> --pattern 'e2e-gvisor-results-*' --dir /tmp/results
$ go run ./test/testrun times -times test/e2e/times.txt -column gvisor -results /tmp/results
```

For `libkrun`, use `e2e-libkrun-results-*` and `-column libkrun`.

`security.yml` needs two settings of the repository, under **Settings >
Advanced Security**:

- The **dependency graph** is on. The dependency review reads it.
- The "default" setup of **CodeQL analysis** is off. GitHub refuses the
  results of the workflow when the default setup is on.

## The OAuth drift check

Sandpit copies some OAuth values from the agents: the client IDs, the
endpoints, the authorize parameters, the redirect forms and the names of
the agent files. A new agent version can change them.
`scripts/oauth-drift.sh` checks the values against the npm packages of
the agents. It also checks the keys of the files for the first start of an
agent (`internal/agents/setup.go`). It downloads the packages with
`npm pack`. It never installs or runs a package.

```console
$ scripts/oauth-drift.sh
$ scripts/oauth-drift.sh --latest codex
$ scripts/oauth-drift.sh gemini@0.71.1
```

With no agent, the script checks `claude-code`, `codex` and `gemini`.
Without `--latest`, it checks the pinned version of the Dockerfile of the
official template. The exit code is 0 when the packages have all values,
1 when a value is missing, a login scope is new or a download fails, and 2
for a usage error. Add a new scope to `Scopes` or `GuestScopes` of the
provider in `internal/oauth/provider.go`. A new scope does not stop a login
in a sandbox.
Run the script before you change the pinned version of one of these
agents. It needs `npm` and `node`.

## The MCP configuration check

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

The agents are `claude`, `codex`, `gemini`, `copilot`, `droid`, `opencode`
and `pi`. With no agent, the script checks all of them. It does not check the
agents with no npm package: `antigravity`, `cursor`, `docker-agent`, `goose`,
`grok` and `kiro`. Without `--latest`, it installs the pinned version of the
Dockerfile of the official template. The script never logs in and sends
no prompt. It runs only on Linux. The exit code is 0 when each agent reads
both entries, 1 when a check or an install fails, and 2 for a usage error.
`NPM` and `GO` give the commands. `TMPDIR` needs about 1 GB of free space.
`TIMEOUT` is the time limit of each agent command in seconds (default
120).

## Upgrade an agent

The daemon makes the official agent templates from files of the vendors,
with no Docker and no Dockerfile (see
[Official agent templates](../design/internals.md#official-agent-templates)).
`templates/<name>/Dockerfile` has the version and the checksums of these
files. This is the pinned version, which the project tests. Users can
select another version with `sandpit agent update` (see
[Agent versions](../templates.md#agent-versions)). To see if a new version
needs a change of Sandpit, run `sandpit agent update <agent>` with a
development build.

To upgrade the pinned version of an agent:

1. Run the OAuth drift check and the MCP configuration check above with the
   new version, when they cover the agent.
2. Change the version of the agent in its Dockerfile.
3. Run `make agent-pins AGENTS=<name>`. It writes the new checksums. It
   stops when the agent needs another version of a dependency, for example
   `GEMINI_NODE_PTY`. Then change that version too, and run it again.
4. When the new version has other packages, change the recipe of the
   template in `templates/layer.go`.
5. Compare the image of the Dockerfile with the layer of the daemon. This
   needs Docker, some gigabytes of free disk space and the network:

   ```console
   $ PLATFORMS=linux/amd64 docker buildx bake --allow fs.write=/var/tmp \
       --provenance=false --file templates/docker-bake.hcl \
       --set codex.output=type=docker,name=check/codex:1,dest=/var/tmp/codex.tar codex
   $ SANDPIT_AGENT_IMAGES=codex=/var/tmp/codex.tar \
       go test -count=1 -run TestDockerfileImage ./internal/templates/agentlayer
   ```

CI does steps 3 and 5 as a check in `templates.yml`.
