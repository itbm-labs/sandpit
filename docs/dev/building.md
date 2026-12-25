# Build Sandpit

This page is for contributors. It tells how to build the programs of
Sandpit and the desktop app, how to run your build, what each make target
does, and how to make the generated code again. For the tools that you
need, see [Tools and dependencies](dependencies.md). For a build on a Mac,
see [Develop on macOS](macos.md). For the Windows code, see
[Develop for Windows](windows.md).

## Build the programs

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
| `sandpit-credential-1password`, `sandpit-credential-vault`, `sandpit-credential-aws`, `sandpit-credential-gcp`, `sandpit-credential-azure` | The built-in credential helpers. The daemon runs a helper to get a secret from a password manager or a secret manager (see [Credential helpers](../credentials.md#credential-helpers)). The daemon finds them next to `sandpitd`. | Static (`CGO_ENABLED=0`). |

The build uses `-trimpath`. It sets the version from the latest Git tag with
`-ldflags -X` into `internal/version`. To set another version, run
`make build VERSION=1.2.3`. At the end, `make check-static` makes sure that
`sandpit`, `sandpitd`, `sandpit-init` and the credential helpers are static,
and that `sandpit-vmm` needs only the C library.

### Build for Arm64

To build for Arm64 on an x86-64 host, give the cross compiler:

```console
$ make build GOARCH=arm64 CC=aarch64-linux-gnu-gcc
```

### The glibc version

`sandpit-vmm` needs the glibc version of the build host, or a later version,
at run time. `make check-glibc` shows the glibc version that
`bin/sandpit-vmm` needs. It fails when this version is newer than
`GLIBC_MAX`. The default is 2.34, the glibc of RHEL 9. The release builds
`sandpit-vmm` in an Ubuntu 22.04 container, so that it runs on glibc 2.34
and later.

## Run your build

You can run your build next to an installed Sandpit. Give the daemon its
own folders, so that it does not change your sandboxes and settings:

1. Set the folders in each terminal that you use:

   ```console
   $ export SANDPIT_CONFIG_DIR=/tmp/sandpit-dev/config
   $ export SANDPIT_DATA_DIR=/tmp/sandpit-dev/data
   $ export SANDPIT_STATE_DIR=/tmp/sandpit-dev/state
   $ export SANDPIT_RUNTIME_DIR=/tmp/sandpit-dev/run
   ```

2. Start the daemon of your build:

   ```console
   $ bin/sandpitd -log-stderr
   ```

   Do not use `sandpit daemon start` here. That command starts the systemd
   service of an installed Sandpit when the host has one.

3. In a second terminal, check the host and start a sandbox. A small
   template makes the first start fast:

   ```console
   $ bin/sandpit doctor
   $ bin/sandpit run shell --template alpine:3.22
   ```

4. Remove the sandbox. A sandbox keeps running when the daemon stops, so
   do this before the next step:

   ```console
   $ bin/sandpit ls
   $ bin/sandpit rm -f NAME
   ```

5. Stop the daemon with Ctrl-C.

The daemon of your build uses the same keychain as an installed Sandpit.
A change of a secret in one of them is thus also a change in the other.

## Build the desktop app

The desktop app is the separate Go module in `desktop/`. It uses Wails
v3.1.0, and it needs cgo on Linux and macOS. The front end is a React
project in `desktop/frontend`. [docs/desktop.md](../desktop.md) tells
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

`make test`, `make vet` and `make staticcheck` do not include the desktop module. Use
`make desktop-test` for its unit tests. `make fmt` and `make fuzz`
include the desktop module. After a change of a bound service or of an
event of package `app`, run `make desktop-bindings` and commit
`desktop/frontend/src/bindings`.

## Make targets

| Command | What it does |
| --- | --- |
| `make install` | Installs the binaries, the credential helpers, the `git-remote-sandpit` link and the systemd user unit. `PREFIX` (default `/usr/local`), `BINDIR`, `LIBDIR` (default `/usr/lib/sandpit`) and `DESTDIR` change the folders. Run `make build` first. |
| `make install GUEST_DIR=<dir>` | Also installs the guest artefacts of `GUEST_ARCH` from `<dir>/<arch>`: `libkrun.so.1` and `libkrunfw.so.5` in `LIBDIR`, and `mke2fs` in `LIBDIR/guest/<arch>`. `GUEST_ARCH` is `GOARCH`, else `go env GOARCH`, else the architecture of the host. |
| `make uninstall` | Removes the installed files. |
| `make check-static` | Checks the ELF headers of the binaries in `bin/` (see [Build the programs](#build-the-programs)). `make build` runs it. |
| `make check-glibc` | Checks the newest glibc version that `GLIBC_CHECK_FILES` (default `bin/sandpit-vmm`) need. `GLIBC_MAX=off` turns the check off. |
| `make guest-tree GUEST_DIR=<dir>` | Copies the guest artefacts of amd64 and arm64 to `bin/guest/<arch>/lib/sandpit` for GoReleaser. When an architecture folder has a `SHA256SUMS` file, the target checks the files against it. It also runs `make check-glibc` on the libraries. |
| `make docs` | Writes `docs/cli.md` from the commands of the CLI, and `docs/api-scopes.md` from the token scopes of the API. Run it after each change of the CLI or of a scope. `TestReference` in `internal/cli` and `TestScopeDoc` in `api` fail when a file is not current. |
| `make agent-pins` | Updates the checksums of the agent packages in `templates/*/Dockerfile`. Run it after each change of an agent version. `AGENTS="codex kiro"` selects the templates. With `AGENT_PINS_FLAGS=-check`, it changes no file, and fails when a checksum is not current. See [Upgrade an agent](ci.md#upgrade-an-agent). |
| `make demo` | Records the demo of `README.md` again, from `test/demo/scenario.yaml` into `docs/images/demo`. It needs Linux and a backend that works. See [The demo of the README](writing.md#the-demo-of-the-readme). |
| `make docs-site` | Builds the documentation site into `DOCS_SITE` (default `.cache/docs-site`), and checks its links and anchors. The generator goes into the virtual environment `DOCS_VENV` (default `.cache/docs-venv`), with the hashes of `website/requirements.txt`. See [website/README.md](../../website/README.md). |
| `make docs-serve` | Builds the documentation site, and shows it on `DOCS_ADDR` (default `127.0.0.1:8000`). |
| `make generate-proto` | Checks the protocol of the driver plug-ins (`pkg/driverplugin/proto`) with the lint rules and the format check of buf at `BUF_VERSION`. Then it generates the Go code into `pkg/driverplugin/internal/driverpb`. See [Generated code](#generated-code). |
| `make sdk-fake` | Builds `bin/sandpit-sdk-fake`, the fake daemon of the SDK tests (`test/sdkfake`), for this computer. |
| `make sdk-generate` | Generates the code of the TypeScript and Python SDKs from `api/openapi.yaml`. It runs `npm ci --ignore-scripts` when `node_modules` is older than `package-lock.json`. The Python tools go into the virtual environment `SDK_VENV` (default `.cache/sdk-venv`), which `PYTHON` (default `python3`) makes. `NPM` gives the npm command. |
| `make completions` | Writes the shell completion files to `bin/completions`. |
| `make vet-windows` | Runs `go vet` with `GOOS=windows` and `CGO_ENABLED=0` for each architecture of `WINDOWS_ARCHES` (amd64 and arm64). See [Develop for Windows](windows.md). |
| `make staticcheck` | Runs [staticcheck](https://staticcheck.dev/) at `STATICCHECK_VERSION` on the packages of the root module and their tests, for Linux, macOS and Windows at the same time. `staticcheck.conf` selects the checks. When a finding is wrong, add `//lint:ignore CHECK reason` above the line. `make lint` runs this target. |
| `make vulncheck` | Looks for known vulnerabilities in the root module and the desktop module with govulncheck at `GOVULNCHECK_VERSION`. It downloads the Go vulnerability database. The desktop module needs the development packages of GTK 4 and WebKitGTK 6.0. |
| `make actionlint` | Checks the files in `.github/workflows` and the workflows of `EXAMPLE_WORKFLOWS` with actionlint at `ACTIONLINT_VERSION`. When `shellcheck` is in `PATH`, actionlint also checks the `run` scripts. `ACTIONLINT_FLAGS` ignores the runner labels `ubuntu-26.04`, which this version does not know. |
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

For the targets that run tests, see
[The test commands](testing.md#the-test-commands).

## Generated code

Do not edit a generated file by hand. Change its source, and run the make
target. Commit the source and the generated files together.

### The daemon API

`api/openapi.yaml` defines the daemon API. `pkg/api/api.gen.go` (the types,
the client and the server) and `pkg/api/spec/spec.gen.go` (the document
itself) are generated from it.

1. Change `api/openapi.yaml`.
2. Run `make generate`.
3. Commit the three files.

CI runs `make generate` and fails if the result is not the same as the
committed files.

### The protocol of the driver plug-ins

`pkg/driverplugin/proto/sandpit/driver/v1/driver.proto` defines the
protocol of the driver plug-ins. The Go code in
`pkg/driverplugin/internal/driverpb` is generated from it. buf deletes each
other file in that folder.

1. Change the `.proto` file.
2. Run `make generate-proto`.
3. Commit the `.proto` file and the generated files.

The `proto-check` job of CI runs `make generate-proto` and fails if the
result is not the same as the committed files.

### The SDKs

The SDKs have generated code too: `sdk/typescript/src/generated` and
`sdk/python/src/sandpit_sdk/_generated`. After a change of
`api/openapi.yaml`, run `make sdk-generate` and commit the result.
`make sdk-check` fails when the generated code is not current.

### The reference pages

`make docs` writes `docs/cli.md` and `docs/api-scopes.md` from the code.
Run it after each change of a command, an option, a help text or a token
scope, and commit the result.

### The bindings of the desktop app

`make desktop-bindings` writes `desktop/frontend/src/bindings`. Run it
after a change of a bound service or of an event of package `app`, and
commit the result.
