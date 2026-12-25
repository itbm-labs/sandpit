# Contributing to Sandpit

This page tells you how to start, where the code is, and which rules apply
to a pull request. The [Code of Conduct](CODE_OF_CONDUCT.md) applies to all
work on the project.

To report a security vulnerability, do not open an issue or a pull request.
Follow [SECURITY.md](SECURITY.md).

## Ways to help

- Report a bug or ask for a feature with the
  [issue forms](https://github.com/itbm-labs/sandpit/issues/new/choose).
- Improve a page in `docs/`.
- Take an issue with the label `good first issue` or `help wanted`. Write a
  comment first, so that two people do not do the same work.
- Look at [ROADMAP.md](ROADMAP.md) for larger work.

Open an issue before you start a large change, a new dependency, or a
change of the API, the policy or a security boundary. Wait for the answer
of a maintainer.

## Quick start

You need Linux, Go, GNU make, Git and a C compiler, for example the
package `build-essential` on Debian and Ubuntu. For a Mac, see
[Develop on macOS](docs/dev/macos.md).

1. Get the code and build it:

   ```console
   $ git clone https://github.com/itbm-labs/sandpit.git
   $ cd sandpit
   $ make build
   ```

2. Run the tests of the package that you change:

   ```console
   $ go test ./internal/policy/...
   ```

3. Run your build next to an installed Sandpit. See
   [Run your build](docs/dev/building.md#run-your-build).

4. Run one end-to-end test in a real gVisor sandbox:

   ```console
   $ scripts/fetch-runsc.sh -a host /tmp/gvisor
   $ export SANDPIT_E2E_RUNSC=/tmp/gvisor/amd64/runsc
   $ make e2e E2E_FLAGS='-v -count=1 -run "^TestLifecycle"'
   ```

   On Arm64, use `arm64` in place of `amd64`. The test also needs
   `newuidmap` and subordinate IDs. See
   [Tools for each task](docs/dev/dependencies.md#tools-for-each-task).

## Repository map

| Folder | Contents |
| --- | --- |
| `cmd/` | The programs: `sandpit` (CLI), `sandpitd` (daemon), `sandpit-vmm` (helper), `sandpit-init` (guest agent) and the credential helpers. |
| `api/`, `pkg/api` | The API definition `openapi.yaml`, and its generated Go code. |
| `internal/cli`, `internal/tui` | The commands and the terminal dashboard. |
| `internal/daemon`, `internal/server` | The parts of the daemon, and the HTTP API. |
| `internal/sandbox` | The life of a sandbox: create, start, stop and remove. |
| `internal/backend`, `internal/vmm` | gVisor, the microVMs and the jailed helper. |
| `internal/guest/agent`, `internal/guestproto` | The guest agent and its protocol. |
| `internal/gateway`, `internal/policy`, `internal/credentials` | The network path, the rules and the injection of secrets. |
| `internal/agents`, `templates/` | The agent adapters and their images. |
| `internal/kits`, `internal/mcpgw` | Kits and the MCP gateway. |
| `pkg/client`, `sdk/` | The SDKs for Go, TypeScript and Python. |
| `desktop/` | The desktop app, a separate Go module. |
| `docs/`, `examples/`, `website/` | The documentation, small projects that people can copy, and the scripts of the documentation site. |
| `test/`, `packaging/`, `scripts/` | End-to-end tests, guest artefacts, packages and scripts. |

[Sandpit internals](docs/design/internals.md) records the decisions that
connect the packages. The [index of the documentation](docs/index.md) lists
all pages.

## Code rules

- Format Go code with the `gofmt` of the Go toolchain of `go.mod`
  (`$(go env GOROOT)/bin/gofmt`). `make lint` checks this and runs
  `go vet` and [staticcheck](https://staticcheck.dev/).
- Follow the [Google Go style guide](https://google.github.io/styleguide/go/).
- Write comments, error messages and log messages in British English and in
  plain language.
- Treat all data from a guest as untrusted. This includes network frames,
  guest agent replies, tar streams, URLs and file paths.
- Add a fuzz test (`FuzzXxx`) for each parser of guest data.
- Add a test for each behaviour that you add or correct.
- Never put a secret value, a header value or a request body in a log, an
  error message, an event or an audit record.
- Keep the exported names and signatures of a package. The doc comments of
  each package are its contract.
- A feature that this version does not have gives a clear error: API code
  `not_implemented` (HTTP 501), CLI exit code 125, and the message
  "<feature> is not available in this version of Sandpit."
- Do not edit generated files. See
  [Generated code](docs/dev/building.md#generated-code).

Change the documentation in the same pull request as the code. The pages
use short sentences and simple words. Read
[Write documentation](docs/dev/writing.md) first.

## AI-assisted contributions

You can use AI tools. You stay responsible for the result:

- Say in the pull request that you used an AI tool, and for which parts.
- Read, understand and test the change before you send it. Answer the
  review questions yourself.
- Sign off the commits with your own name. A tool cannot certify the origin
  of code, so it never signs off for itself. A `Co-Authored-By` line can
  name the tool.
- Do not send pull requests or issues that no person examined. A maintainer
  can close them with no review.

[AGENTS.md](AGENTS.md) has the instructions for coding agents.

## Sign your commits

Sandpit uses the [Apache License 2.0](LICENSE). You keep the copyright of
your work. The project asks for no copyright assignment and no contributor
licence agreement.

Each commit must have a `Signed-off-by` line with your real name and email
address. The line certifies that you wrote the change, or that you have the
right to send it under the licence of the project. The full text is the
[Developer Certificate of Origin](DCO). To add the line, use
`git commit -s`:

```console
$ git commit -s -m "policy: add CIDR rules for IPv6"
```

The commit message then ends with this line:

```text
Signed-off-by: Your Name <you@example.com>
```

To add a sign-off to the last commit, run `git commit --amend -s`. To add
it to all commits of a branch, run `git rebase --signoff main`. To check
the commits of your branch, run `sh scripts/dco-check.sh main`. CI runs
the same check for each pull request.

## Pull requests

1. Keep each pull request to one change.
2. Write a commit message with a short summary line, a blank line and a
   body that tells why you made the change.
3. Run `make lint test` before you push.
4. Add a line to the `Unreleased` section of [CHANGELOG.md](CHANGELOG.md)
   when a user can see the change.
5. Fill in the form of the pull request.

A maintainer reviews each pull request. The project is small, so a first
answer can take a week. After a week with no answer, write a comment.
[GOVERNANCE.md](GOVERNANCE.md) tells who decides, and how you become a
maintainer.

## More for contributors

- [Build Sandpit](docs/dev/building.md)
- [Test Sandpit](docs/dev/testing.md)
- [Tools and dependencies](docs/dev/dependencies.md)
- [Develop on macOS](docs/dev/macos.md)
- [Develop for Windows](docs/dev/windows.md)
- [Continuous integration](docs/dev/ci.md)
- [Write documentation](docs/dev/writing.md)
- [Release Sandpit](docs/dev/releasing.md)
