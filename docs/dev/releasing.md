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
   the user how to install Sandpit with the installer script. Also remove
   the item for the first release from [ROADMAP.md](../../ROADMAP.md).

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
2. macOS tarballs: `packaging/macos/build-tarball.sh` makes a tarball for
   arm64 on an Apple silicon runner, and a tarball for amd64 on an Intel
   runner. This job is off. The repository variable
   `SANDPIT_RELEASE_DARWIN=true` turns it on. The project publishes no
   macOS files until `e2e-vz.yml` passes on the Intel runners of GitHub.
   Keep the job off until then. Apple silicon is a preview until
   `e2e-vz.yml` also passes on a Mac with Apple silicon. Tell this in the
   release notes. The programs run on macOS 13 and later, and the script
   checks this. `NOTICE` lists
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
6. Desktop app disk images: for arm64 and amd64, `Sandpit.app` with all
   programs of the macOS tarball, its update archive and the disk image
   (`packaging/macos/make-dmg.sh`). It signs and notarises as the macOS
   tarball job does. The jobs 5 and 6 are off. The repository variable
   `SANDPIT_RELEASE_DESKTOP=true` turns them on. Job 6 also needs
   `SANDPIT_RELEASE_DARWIN=true`.
7. GoReleaser (`.goreleaser.yaml`) runs in an Ubuntu 22.04 container, so
   that `sandpit-vmm` needs only glibc 2.34. `make check-glibc` stops the
   release when `sandpit-vmm` or libkrun needs a newer glibc. The job
   also adds the installer `scripts/install.sh` and the files of the jobs
   2 to 6 that ran to the release. When the secret `SANDPIT_RELEASE_KEY`
   exists, it signs `checksums.txt` also with OpenSSH. See
   [The release key](#the-release-key).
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
15. Homebrew formula (`homebrew`): after a release with the macOS tarballs,
    `scripts/homebrew-formula.sh` writes the formula `sandpit.rb` from the
    template `packaging/homebrew/sandpit.rb` and from `checksums.txt`. The
    job installs and tests the formula on an Apple silicon runner, and adds
    it to the release. It pushes the formula to a Homebrew tap only when the
    tap is on. See [Turn on the Homebrew tap](#turn-on-the-homebrew-tap).

The jobs 9 to 11 are off. The repository variable
`SANDPIT_RELEASE_SDK=true` turns them on. The jobs use trusted publishing,
so the repository has no npm or PyPI token. Before you turn them on, make
the GitHub environments `npm` and `pypi`. Then add a trusted publisher on
npmjs.com and on PyPI. [docs/sdks.md](../sdks.md#publish-the-packages)
gives the steps. npmjs.com adds a trusted publisher only to a package that
exists, so the first version of the npm package may need a publish by hand.

## The files of a release

The release is for Linux on x86-64 and Arm64. It has tarballs, `.deb` and
`.rpm` packages, SBOMs, the installer `install.sh`, `checksums.txt`, a
keyless cosign signature of `checksums.txt` and, with the release key, the
OpenSSH signature `checksums.txt.sig`. The packages and tarballs contain the
credential helpers next to `sandpitd`. The packages also contain
`/usr/lib/sandpit/runsc`, `/usr/lib/sandpit/gvisor-bin/`,
`/usr/lib/sandpit/libkrun.so.1`, `/usr/lib/sandpit/libkrunfw.so.5` and
`/usr/lib/sandpit/guest/<arch>/mke2fs` (in a tarball: `lib/sandpit/...`).
`packaging/licenses` has the complete licence of gVisor. When you change
`PINNED_RELEASE` in `scripts/fetch-runsc.sh`, compare that file with the
`LICENSE` of gVisor, and change `TestedRelease` in
`internal/backend/gvisor/runscpath`. The release also has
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
only on the GitHub release. Sandpit has no apt or dnf repository and no
Homebrew tap yet.

## Test the release configuration

To test the release configuration on your computer, put the guest
artefacts in a folder (see the top of `.goreleaser.yaml`), then run:

```console
$ SANDPIT_GUEST_DIR=/tmp/guest GLIBC_MAX=off goreleaser release --snapshot --clean --skip=publish,sign
```

## The release key

The cosign signature needs the program `cosign`, which few computers have.
So `scripts/install.sh` and `sandpit upgrade` check a second signature of
`checksums.txt`, which an OpenSSH key makes. This signature is off until the
repository has the key.

Do these steps before the first release. A Sandpit that was built with no
public key cannot check the signature, so its users must install `cosign`
or run the installer again to update.

1. Make a key with no passphrase, on a computer that you trust:

   ```console
   $ ssh-keygen -t ed25519 -N '' -C sandpit-release -f sandpit-release-key
   ```

2. Add the private key as a secret of the repository:

   ```console
   $ gh secret set SANDPIT_RELEASE_KEY --repo itbm-labs/sandpit < sandpit-release-key
   ```

   You can also open **Settings**, **Secrets and variables**, **Actions** in
   GitHub, and paste the complete file, with its first and last line.

3. Add the public key to the repository:

   ```console
   $ scripts/release-key.sh add sandpit-release-key.pub
   ```

   The command changes `packaging/release/allowed_signers` and
   `scripts/install.sh`. The programs get the key from the first file.

4. Commit the two files, and merge them to `main` before you push the tag.
5. Keep a copy of the private key in a safe place with no network, for
   example in a password manager. Then remove the file `sandpit-release-key`.

The release job checks the key before it builds:

| Secret | Public key in the repository | Result |
| --- | --- | --- |
| No | No | The release has only the cosign signature. |
| Yes | No | The release has both signatures, and the job shows a warning: nobody can check the OpenSSH signature. |
| Yes | The key of the secret | The release has both signatures. |
| Yes | Only another key | The job stops. |
| No | Yes | The job stops, because the installer refuses a release with no signature. |

To change the key, use two releases. So the users of the old version can
update:

1. Make the new key, and add its public key with `scripts/release-key.sh add`.
   Do not change the secret.
2. Publish a release. The old key signs it, and it has both public keys.
3. Change the secret `SANDPIT_RELEASE_KEY` to the new private key. The next
   releases have the new signature.
4. When most users have the release of step 2, remove the line of the old
   key from `packaging/release/allowed_signers`. Then run
   `scripts/release-key.sh sync`.

If somebody else got the private key, do not use two releases. Remove the
line of the old key, add the new key, change the secret, and publish a
release at once. Tell the users in a security advisory to run the installer
again: their `sandpit upgrade` trusts only the old key.

## The installer

`scripts/install.sh` is an asset of each release. The address in the
documentation is `releases/latest/download/install.sh`, so a change of the
script comes to the users with the next release. The script must work with
each POSIX shell.

- `go test ./test/installer` runs the script against a local server with
  made-up releases, with each shell of your computer. It changes nothing on
  the computer.
- `scripts/test-installer.sh` does the same in containers of the
  distributions, and also installs, updates and removes real packages. It
  needs Docker or Podman (`CONTAINER_ENGINE=podman`). Give an image to test
  only one distribution, for example `scripts/test-installer.sh fedora:44`.
- The workflow `installer.yml` runs `shellcheck`, the containers and the
  tests on macOS when a file of the installer changes.

`sandpit upgrade` (`internal/update`) does the same update in Go. Both use the
same names of the release files, the same folder for the old version and the
same test for a release folder. When you change one of them, change the other
too. The tests of `internal/update` and `internal/cli` use the made-up
releases of `internal/update/updatetest`.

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

## Turn on the documentation site

`website/` makes a static site from the pages in `docs/`. `docs.yml` builds and
checks it for each change, but it publishes nothing until the owner of the
project turns on GitHub Pages:

1. Open **Settings**, **Pages** of the repository. Under **Build and
   deployment**, set **Source** to **GitHub Actions**.
2. Open **Settings**, **Environments**, **github-pages**. Make sure that only
   the branch `main` can deploy.
3. Set the repository variable `SANDPIT_DOCS_SITE` to `true` (**Settings**,
   **Secrets and variables**, **Actions**, **Variables**).
4. Start the workflow on `main`:

   ```console
   $ gh workflow run docs.yml --ref main
   ```

5. Open `https://itbm-labs.github.io/sandpit/`. Check the home page, the search,
   the dark theme, and an address that does not exist, for example
   `https://itbm-labs.github.io/sandpit/none/`.
6. Set the address as the **Website** of the repository: open the settings
   button next to **About** on the page of the repository.
7. Add a link to the site to `README.md`. Before this step, no page has such a
   link.

After that, each change of the documents on `main` publishes the site. The site
has the documents of `main`, and not the ones of a release.

For another address, for example a domain of the project, change `site_url` in
`website/mkdocs.yml`. To turn the site off, remove the variable, and select
**Unpublish site** in **Settings**, **Pages**.

## Turn on the Homebrew tap

Each release with macOS files has the formula `sandpit.rb`. Homebrew installs
a formula only from a tap, which is a Git repository. To give the formula to
users with one command, the owner of the project turns on a tap:

1. Make a public GitHub repository with the name `homebrew-NAME`, for example
   `homebrew-tap`. Add a README file, so that the repository has a first
   commit.
2. Make a fine-grained personal access token. Give it access only to this
   repository, with the permission **Contents: Read and write**.
3. In the Sandpit repository, set the repository variable
   `SANDPIT_HOMEBREW_TAP` to `OWNER/homebrew-NAME`.
4. In the Sandpit repository, set the secret `SANDPIT_HOMEBREW_TAP_TOKEN` to
   the token.
5. Write a note of the date on which the token expires. Make a new token
   before that date.
6. After the first release that uses the tap, change
   [Install with Homebrew](../install.md#install-with-homebrew). The command
   for users is then `brew install OWNER/NAME/sandpit`.

The next release writes `Formula/sandpit.rb` in the tap. The job does not
write a pre-release to the tap. It also does not replace a newer version with
an older version. Without the variable or the token, the job changes no tap,
and the release still has the formula.

When GitHub makes the releases of the repository immutable, a job cannot add
a file after the release. The upload of `sandpit.rb` then fails. Do not turn
on immutable releases while the job works in this way.

To write the formula of a release by hand, use its `checksums.txt`:

```console
$ scripts/homebrew-formula.sh -v 1.2.3 -c checksums.txt sandpit.rb
```
