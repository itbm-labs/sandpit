# Release Sandpit

This page is for maintainers. It tells how to prepare a release, what the
release workflow does, and which files a release has.

## Prepare a release

1. Make sure that CI passes on `main`.
2. In [CHANGELOG.md](../../CHANGELOG.md), change the heading `Unreleased`
   to the version and the date, for example `## [0.1.0] - 2026-01-31`. Add
   a new, empty `Unreleased` section above it, and add the link of the
   version at the end of the file. The text of the section becomes the text
   of the GitHub release. A pre-release needs no section: it gets the text
   of `Unreleased`.
3. Check the changelog and the documentation:

   ```console
   $ sh scripts/release-check.sh 0.1.0
   ```

   The packages contain `README.md` and the pages of `docs/`. Before the
   first release, these pages say that there is no release, and the script
   lists each such text. Change each text in the same pull request. Tell
   the user how to install a package. Also remove the item for the first
   release from [ROADMAP.md](../../ROADMAP.md).

   When the SDK jobs are on, add the option `--sdk`. The script then also
   lists the texts that say that the SDK packages are not published.
4. Merge this change into `main`.
5. Make the tag `vX.Y.Z` on that commit, and push the tag. A tag with a
   suffix, for example `v0.2.0-rc.1`, makes a pre-release.
6. When the workflow is complete, install a package of the release on a
   clean host, and run `sandpit doctor` and one sandbox.

The first job of the workflow runs the same script. When it finds a
problem, the workflow stops before it publishes a file. Delete the tag,
correct the problem, and start again at step 3.

## The jobs of the release workflow

A maintainer pushes a tag `vX.Y.Z`. The release workflow
(`.github/workflows/release.yml`) has fourteen jobs:

1. Guest artefacts: `guest.yml` builds the guest artefacts for amd64 and
   arm64, or gets them from its cache. It also runs the KVM smoke test.
2. macOS tarball: this job is off. The repository variable
   `SANDPIT_RELEASE_DARWIN=true` turns it on. The project publishes no
   macOS files until `e2e-vz.yml` has passed once on a Mac with Apple
   silicon. Keep the job off until then. The job builds `sandpitd` and
   `sandpit-vmm` with `CGO_ENABLED=1` (see
   [Develop on macOS](macos.md)). `NOTICE` lists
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
6. Desktop app disk image: `Sandpit.app` with the CLI, the daemon and
   `sandpit-vmm`, its update archive and the disk image
   (`packaging/macos/make-dmg.sh`). It signs and notarises as the macOS
   tarball job does. The jobs 5 and 6 are off. The repository variable
   `SANDPIT_RELEASE_DESKTOP=true` turns them on. Job 6 also needs
   `SANDPIT_RELEASE_DARWIN=true`.
7. GoReleaser (`.goreleaser.yaml`) runs in an Ubuntu 22.04 container, so
   that `sandpit-vmm` needs only glibc 2.34. `make check-glibc` stops the
   release when `sandpit-vmm` or libkrun needs a newer glibc. The job
   also adds the files of the jobs 2 to 6 that ran to the release.
   `scripts/release-notes.sh` gives the text of the release from
   `CHANGELOG.md`.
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
12. Build provenance (`attest`): after the GitHub release, the job makes
    an attestation of all files in `checksums.txt` with `actions/attest`.
    The attestation names the commit and the workflow run that made each
    file. GitHub stores it in the repository. When the job fails, run it
    again: it does not change the release.
13. Changelog and documentation (`check`): this job runs before all other
    jobs. It runs `scripts/release-check.sh` for the tag, with `--sdk` when
    the SDK jobs are on.
14. Digests of the base templates (`base-digests`): before the builds, the
    job runs `make base-digests` and checks the cosign signature of each
    image. The builds pin the base templates to these digests with
    `-ldflags -X`. When the registry does not have all the base templates,
    the job shows a warning, and the release has no pins.

The jobs 9 to 11 are off. The repository variable
`SANDPIT_RELEASE_SDK=true` turns them on. The jobs use trusted publishing,
so the repository has no npm or PyPI token. Before you turn them on, make
the GitHub environments `npm` and `pypi`. Then add a trusted publisher on
npmjs.com and on PyPI. [docs/sdks.md](../sdks.md#publish-the-packages)
gives the steps. npmjs.com adds a trusted publisher only to a package that
exists, so the first version of the npm package may need a publish by hand.

## The files of a release

The release is for Linux on x86-64 and Arm64. It has tarballs, `.deb` and
`.rpm` packages, SBOMs, `checksums.txt` and a keyless cosign signature of
`checksums.txt`. The packages and tarballs contain the credential helpers
next to `sandpitd`. The packages also contain `/usr/lib/sandpit/libkrun.so.1`,
`/usr/lib/sandpit/libkrunfw.so.5` and `/usr/lib/sandpit/guest/<arch>/mke2fs`
(in a tarball: `lib/sandpit/...`). The release also has
`sandpit-guest-src_<version>.tar`, the GPL and LGPL source of the guest
kernel, libkrunfw and e2fsprogs (see
[packaging/guest/README.md](../../packaging/guest/README.md#the-source-archive)).
The release has no macOS, Windows or desktop files while their jobs are
off.

The build provenance attestation covers all files in `checksums.txt`. After
a release, check it on one file (see
[Verify a release](../install.md#verify-a-release)).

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

## Reproducible builds

The builds are reproducible: the same commit gives the same static
binaries. `sandpit-vmm` is a cgo build, so its result also depends on the
versions of the C compiler and of glibc. The project publishes the packages
only on the GitHub release. Sandpit has no apt or dnf repository yet.

## Test the release configuration

To test the release configuration on your computer, put the guest
artefacts in a folder (see the top of `.goreleaser.yaml`), then run:

```console
$ SANDPIT_GUEST_DIR=/tmp/guest GLIBC_MAX=off goreleaser release --snapshot --clean --skip=publish,sign
```

## The templates

`templates/base` makes the three base templates `base:1-slim`,
`base:1-docker` and `base:1` in `ghcr.io/itbm-labs/sandpit`. CI builds them
again each week and signs them with cosign. Each build also has a tag with
its date, for example `base:1-20261224-slim`. Do not delete these images from
the registry: the releases pin them by digest. CI builds the agent
templates only to check their Dockerfiles. The Sandpit binaries embed the
agent folders and `templates/docker-bake.hcl` (the Go package in
`templates/`), and Sandpit builds each agent template on the computer of
the user. A change to a file of an agent folder (but not its README) or to
the bake file gives the template a new name, so that users build it again.
