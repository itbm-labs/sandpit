# Develop on macOS

This page is for contributors. It tells how to build and test the macOS
backend (vz) on a Mac, and how to check the macOS code on Linux. To
install and use Sandpit on a Mac, see [macOS](../install.md#macos).

## Build the programs on a Mac

`make build` is for Linux. It builds `sandpit-init` for Linux on each
host, but it builds `sandpitd` with `CGO_ENABLED=0`. On macOS, such a
`sandpitd` has no FSEvents source for the file event replay. On a Mac,
build the programs with `go build`, as in
[Build the vz backend from source](../install.md#build-the-vz-backend-from-source):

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

## Run the end-to-end tests on a Mac

`make e2e` and `make bench` also run `make build`. To run the end-to-end
tests on a Mac, give the folder of the programs in `SANDPIT_E2E_BIN`, and
run `go test` yourself:

```console
$ TMPDIR=/tmp SANDPIT_E2E_BIN=$PWD/out SANDPIT_E2E_BACKEND=vz go test -tags e2e -count=1 -timeout 140m ./test/e2e/...
```

`TMPDIR=/tmp` keeps the paths of the test sockets short: a Unix socket
path has at most 104 bytes on macOS. The helper of a sandbox keeps running
when its daemon stops, so stop the programs of a failed run yourself.

## Check the macOS code on Linux

```console
$ GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 go vet ./...
```

The cgo files of the vz helper and of the FSEvents source need a
Mac.

## Tests in CI

The `macos` job of `ci.yml` builds the programs and runs the unit tests of
the macOS code. `e2e-vz.yml` runs the end-to-end tests. See
[The jobs](ci.md#the-jobs).
