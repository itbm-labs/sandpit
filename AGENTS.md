# Instructions for coding agents

This page is for coding agents that work on the Sandpit repository. People
start with [CONTRIBUTING.md](CONTRIBUTING.md). Its rules also apply to you.

Sandpit runs coding agents in sandboxes on the computer of the user. The
code in a sandbox is hostile by design. A mistake in this repository can
give it the files, the keys or the network of the user.

## Build and test

| Task | Command |
| --- | --- |
| Build all programs into `bin/` | `make build` |
| Test one package | `go test ./internal/policy/...` |
| Test with the race detector | `CGO_ENABLED=1 go test -race ./internal/policy/...` |
| Fuzz one target | `go test -run '^$' -fuzz '^FuzzParsePattern$' -fuzztime 30s ./internal/policy` |
| Check the format, run `go vet` and staticcheck | `make lint` |
| Check the macOS code on Linux | `GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 go vet ./...` |
| Check the Windows code on Linux | `make vet-windows` |
| Run one end-to-end test | `make e2e E2E_FLAGS='-v -count=1 -run "^TestLifecycle"'` |
| Test the desktop module | `go -C desktop test ./internal/...` |
| Check the links and the lists in the documentation | `go test ./test/repofiles` |

- Test the packages that you changed. The full test suite takes a long time.
- The end-to-end tests need `runsc`. See
  [End-to-end tests](docs/dev/testing.md#end-to-end-tests).
- `desktop/` is a separate Go module. `go test ./...` in the root does not
  include it.

## Where the code is

The [repository map](CONTRIBUTING.md#repository-map) lists the folders.
Read the `Package` comment of a package before you change it: it is the
contract of the package. [Sandpit internals](docs/design/internals.md) has
the decisions that connect packages. It is long, so search in it.

## Rules

- Treat each byte from a guest as hostile: limit the length, check the form,
  and remove control characters before you show or log a text. Look for an
  existing function first, for example `cleanText` in `internal/sandbox`
  and package `internal/termtext`.
- Add a fuzz test for each new parser of guest data, and list it in the
  [fuzz tables](docs/dev/testing.md#fuzz-targets).
- Never write a secret, a header value or a request body into a log, an
  error, an event or a test fixture.
- Think about each backend (gVisor and the microVMs), each operating
  system, an old daemon with a new CLI, and an old guest agent with a new
  daemon. A guest agent sends the list of its features.
- See a new test fail before you correct the code. Never skip, weaken or
  delete a test to make a run pass.
- Do not edit generated files. Change the source and run the make target.
  See [Generated code](docs/dev/building.md#generated-code).
- After a change of the CLI, run `make docs`. After a change of
  `api/openapi.yaml`, run `make generate` and `make sdk-generate`.
- Add no dependency when the standard library or a module of `go.mod` can do
  the work. See
  [Add or change a dependency](docs/dev/dependencies.md#add-or-change-a-dependency).
- Write British English in short, active sentences. See
  [Write documentation](docs/dev/writing.md).
- An error message tells what happened and what to do next.
- Change the documentation, and `CHANGELOG.md` when a user can see the
  change, in the same pull request.

## Commits

- Make small commits. Write a short summary line, a blank line and a body
  that tells why.
- Do not add a `Signed-off-by` line for yourself. The person who sends the
  change signs off. See
  [AI-assisted contributions](CONTRIBUTING.md#ai-assisted-contributions).
- Do not push, open a pull request or write to an issue when the person did
  not ask for it.
