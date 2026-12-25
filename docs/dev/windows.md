# Develop for Windows

This page is for contributors. It tells how to check the Windows code on
Linux, and how to run the tests of the openvmm backend on a Windows host.
To install and use Sandpit on Windows, see
[Windows](../install.md#windows). The facts about OpenVMM that the backend
depends on are in [Sandpit Windows spike](../design/windows-spike.md).

## Check the Windows code on Linux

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

## Run the unit tests on Windows

The unit tests of the Windows code run only on Windows. The `windows` job
of `ci.yml` runs all unit tests on x64 and Arm64 (see
[Unit tests on Windows and macOS](testing.md#unit-tests-on-windows-and-macos)).
On a Windows computer, run the commands of that job. Set
`SANDPIT_TEST_KEYCHAIN=1` to run `TestRealKeychain` and
`TestRealKeychainChunks` against the real Credential Manager.

## Run the end-to-end tests on Windows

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
