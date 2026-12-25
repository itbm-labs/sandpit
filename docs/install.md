# Install Sandpit

This page tells you how to install Sandpit, prepare the host for the gVisor
and libkrun backends, and start the daemon.

> **There is no release yet.** The releases page has no files. Today,
> build Sandpit from source on Linux: follow
> [Install from source](#install-from-source). The other parts of this page
> tell what a release contains and how you install it.

The first release is for Linux hosts. The code also has the vz backend for
macOS and the openvmm backend for Windows (see [macOS](#macos) and
[Windows](#windows)). The optional desktop app has its own packages (see
[Install the desktop app](#install-the-desktop-app)).

## Requirements

| Item | Requirement |
| --- | --- |
| Operating system | Linux on x86-64 (amd64) or Arm64 (aarch64). |
| Landlock | Recommended: Linux 5.13 or later with `landlock` in the list of security modules. Without it, `sandpit doctor` shows `helper-jail` as a limited feature. |
| Virtualisation | Not necessary for the gVisor backend. It uses the systrap platform, which needs no KVM. The libkrun backend needs `/dev/kvm`, and your user must be able to open it for reading and writing. See [Prepare the host for the libkrun backend](#prepare-the-host-for-the-libkrun-backend). |
| gVisor | `runsc`. The `.deb` and `.rpm` packages contain it. |
| User namespaces | The `newuidmap` and `newgidmap` helpers: package `uidmap` on Debian and Ubuntu, `shadow-utils` on Fedora and RHEL. |
| Subordinate IDs | A range of at least 65536 IDs for your user in `/etc/subuid` and `/etc/subgid`. |
| Service manager | A systemd user session is recommended. Without it, use `sandpit daemon start`. |
| Keychain | Optional: a Secret Service provider, such as GNOME Keyring or KeePassXC. Without it, Sandpit uses a file. See [Credentials](credentials.md#secret-store). |
| Git | Optional: `git` on the host, for [clone mode](workspaces.md#clone-mode). Clone mode also needs the Git remote helper `git-remote-sandpit` in `PATH`. The packages, the tarball and `make install` have it. |
| Desktop app | Optional: GTK 4 and WebKitGTK 6.0, for example on Ubuntu 24.04 or Fedora 40 and later. See [Install the desktop app](#install-the-desktop-app). |

The daemon runs as your user, not as root. You need `sudo` only to install
the package and to add subordinate IDs.

On Ubuntu 23.10 and later, AppArmor restricts unprivileged user namespaces.
Sandpit needs an AppArmor profile there. The packages install it. See
[AppArmor on Ubuntu](#apparmor-on-ubuntu).

## Supported distributions

The release files are for Linux on x86-64 and Arm64 with glibc 2.34 or
later. These distributions have a glibc that is new enough:

| Distribution | Versions | File |
| --- | --- | --- |
| Debian | 12 (bookworm) and later | `.deb` package or tarball |
| Ubuntu | 22.04 and later | `.deb` package or tarball |
| RHEL, AlmaLinux, Rocky Linux | 9 and later | `.rpm` package or tarball |
| Fedora | The supported versions | `.rpm` package or tarball |

The release does not run on distributions with an older glibc, for
example Debian 11, Ubuntu 20.04 or RHEL 8. It also does not run on
distributions with the musl C library, for example Alpine Linux. On these
hosts, build Sandpit from source. See [Install from source](#install-from-source).

## macOS

The vz backend runs each sandbox in a microVM with Virtualization.framework.
It is in the code, but the releases have no macOS files yet. The project
publishes macOS files only after the end-to-end tests of the vz backend
(`.github/workflows/e2e-vz.yml`) pass. Until then, build the vz backend
from source, for development and tests only.

The status is different for the two types of Mac:

| Mac | Status |
| --- | --- |
| Intel | CI runs the end-to-end tests on the Intel macOS runners of GitHub, which can boot a microVM. |
| Apple silicon | Preview. The Apple silicon runners of GitHub have no nested virtualisation, so they cannot boot a microVM. CI builds the programs and runs their unit tests there. The end-to-end tests have not passed on a Mac with Apple silicon yet. |

### Requirements on macOS

| Item | Requirement |
| --- | --- |
| Mac | A Mac with Apple silicon or an Intel processor. |
| macOS | macOS 13 or later. macOS 26 is the last version for Intel Macs. In a macOS virtual machine, the vz backend works only when the host gives nested virtualisation. |

A build from source also needs these items:

| Item | Requirement |
| --- | --- |
| Build tools | Go (the version in `go.mod`) and the Xcode Command Line Tools, for the cgo builds of `sandpitd` and `sandpit-vmm`. |
| Guest files | The guest kernel and `mke2fs` for the architecture of the Mac. The kernel is `Image` on Apple silicon and `bzImage` on an Intel Mac. The scripts in [packaging/guest](../packaging/guest/README.md) build the files on a Linux host. The CI workflow `guest.yml` also gives them in the artefacts `sandpit-guest-linux-arm64` and `sandpit-guest-linux-amd64`. |

On macOS, the daemon has one backend, `vz`. The backend settings `auto`
and `microvm` select it. The backends `gvisor` and `libkrun` need Linux.

### Install with Homebrew

There is no Homebrew formula yet, because the releases have no macOS files.
A release with macOS files also has the formula `sandpit.rb`. It installs
the tarball of the release for your Mac. The project has no Homebrew tap,
and Homebrew installs a formula only from a tap. So make a local tap for
the file:

1. Download `sandpit.rb` from the
   [releases page](https://github.com/itbm-labs/sandpit/releases).
2. Make a tap on your Mac, and copy the formula into it:

   ```console
   $ brew tap-new --no-git local/sandpit
   $ cp sandpit.rb "$(brew --repository local/sandpit)/Formula/"
   ```

3. Install Sandpit:

   ```console
   $ brew install local/sandpit/sandpit
   ```

4. Start the daemon:

   ```console
   $ sandpit daemon start
   ```

5. Check the host:

   ```console
   $ sandpit doctor
   ```

To update Sandpit, copy the formula of the new release into the tap. Then
upgrade the formula and start the new daemon. The sandboxes keep running:

```console
$ brew upgrade local/sandpit/sandpit
$ sandpit daemon restart
```

Obey these rules:

- After a login, the first command that needs the daemon starts it. To start
  it at login, use the desktop app. See
  [Start the daemon at login](desktop.md#start-the-daemon-at-login).
- Do not use `brew services` for the daemon. The formula has no service.
- Homebrew stops working on Intel Macs in September 2027 or later. See the
  [support tiers of Homebrew](https://docs.brew.sh/Support-Tiers). Then
  use the tarball, which does not need Homebrew.

To remove Sandpit, first do steps 1 and 2 of
[Remove Sandpit](#remove-sandpit). Then remove the formula:

```console
$ brew uninstall local/sandpit/sandpit
```

To keep your data, use `sandpit daemon stop` in place of step 2.

The formula also has the Linux tarballs. On Linux, use the `.deb` or `.rpm`
package if you can, because the formula does not install `runsc` and the
AppArmor profile.

### Install from the macOS tarball

A release with macOS files has the tarball
`sandpit_<version>_darwin_arm64.tar.gz` for Apple silicon and
`sandpit_<version>_darwin_amd64.tar.gz` for Intel Macs. It has the same
programs as the Linux tarball, and the guest files in `lib/sandpit`.

1. Download the tarball of your Mac and verify it. See
   [Verify a release](#verify-a-release).
2. Extract it into a folder that stays, for example `~/.local`:

   ```console
   $ mkdir -p ~/.local
   $ tar -xzf sandpit_<version>_darwin_arm64.tar.gz -C ~/.local
   ```

3. Add the new folder to your `PATH`. For zsh, add this line to `~/.zshrc`:

   ```sh
   export PATH="$HOME/.local/sandpit_<version>_darwin_arm64:$PATH"
   ```

4. Open a new terminal, and start the daemon:

   ```console
   $ sandpit daemon start
   ```

Keep all files of the folder together. The daemon finds its helpers next to
its own program, and the guest files in `lib/sandpit`. The folder `share` has the
shell completion and the man pages.

### Build the vz backend from source

Do these steps on the Mac. The commands build for the architecture of the
Mac.

1. Build the programs into one folder, for example `out`:

   ```console
   $ ARCH="$(go env GOARCH)"
   $ mkdir -p "out/lib/sandpit/guest/$ARCH"
   $ CGO_ENABLED=0 go build -trimpath -o out/ ./cmd/sandpit ./cmd/sandpit-credential-*
   $ CGO_ENABLED=1 go build -trimpath -o out/ ./cmd/sandpitd ./cmd/sandpit-vmm
   $ CGO_ENABLED=0 GOOS=linux go build -trimpath -o out/ ./cmd/sandpit-init
   $ ln -sf sandpit out/git-remote-sandpit
   ```

   `sandpit-init` runs in the Linux guest, so it is a Linux program of the
   same architecture as the Mac. `sandpitd` needs cgo for the host file
   events (FSEvents). A `sandpitd` built with `CGO_ENABLED=0` gives no file
   events on macOS.

2. Copy the guest kernel into the folder. `GUEST` is the folder with the
   guest files. On Apple silicon, the kernel is `Image`:

   ```console
   $ install -m 0644 GUEST/Image out/lib/sandpit/Image
   ```

   On an Intel Mac, the kernel is `bzImage`:

   ```console
   $ install -m 0644 GUEST/bzImage out/lib/sandpit/bzImage
   ```

3. Copy `mke2fs` into the folder:

   ```console
   $ install -m 0755 GUEST/mke2fs "out/lib/sandpit/guest/$ARCH/mke2fs"
   ```

4. Sign `sandpit-vmm` with the virtualisation entitlement. An ad hoc
   signature is enough:

   ```console
   $ codesign --force --sign - --entitlements packaging/macos/vz.entitlements out/sandpit-vmm
   ```

5. Start the daemon:

   ```console
   $ out/sandpit daemon start
   ```

6. Check the host:

   ```console
   $ out/sandpit doctor
   ```

   The line `backend vz` must show `available`. Else it shows each problem
   and what to do.

The daemon finds the kernel in the folder of `sandpitd`, then in
`lib/sandpit` in that folder, then in `../lib/sandpit`. It uses
`guest/<arch>/mke2fs` of the same folder. The setting `microvm.kernel_path`
selects another kernel. On Apple silicon, the kernel must be an
uncompressed arm64 kernel. On an Intel Mac, it must be an x86-64 kernel in
the bzImage format.

To make the folder and the tarball as the release does, use
`packaging/macos/build-tarball.sh`. The top of the script tells how.

On macOS, `sandpit doctor` does not do the checks of the Linux backends:
`runsc`, `newuidmap`, `newgidmap`, `/etc/subuid`, `/etc/subgid`, the user
namespaces, AppArmor and `/dev/kvm`. It shows the line `host` in their
place. Look at the lines `daemon` and `backend vz`, and at the line
`default backend` when doctor shows it.

To check the helper without the daemon, run its probe. The probe checks
the entitlement, validates a test VM and applies the Seatbelt profile. It
writes one JSON object. Empty `vz`, `config` and `seatbelt` fields tell
that the checks passed. On an Intel Mac, use `bzImage` in place of `Image`:

```console
$ dir="$(mktemp -d /tmp/vzprobe.XXXXXX)"
$ out/sandpit-vmm vz --probe --dir "$dir" --kernel out/lib/sandpit/Image
```

### Limits of the vz backend

- The helper of a sandbox keeps running when the daemon stops. A builder
  VM, which makes the base disk of a template, stops with the daemon.
- The memory use that `sandpit inspect` shows comes from the guest.
  The microVM can use more memory on the host than this value.
- The setting `file_events.max_watches` does not apply on macOS.
- macOS can ask for permission when a workspace is in Documents, Desktop,
  Downloads or iCloud Drive, because a process of Virtualization.framework
  reads the shared folders.
- Until the Seatbelt profile of the helper applies, the helper has the
  network of your user, because macOS has no network namespaces. See
  [The vz backend on macOS](security.md#the-vz-backend-on-macos).

## Windows

The openvmm backend runs each sandbox in a microVM with OpenVMM on the
Windows Hypervisor Platform (WHP). It is in the code, but the releases
have no Windows files yet. The project publishes the Windows installer
and the winget package only when the openvmm backend is ready. The
end-to-end tests of the openvmm backend (`.github/workflows/e2e-openvmm.yml`)
run on a self-hosted Windows host with WHP.

The CI job `windows` builds the Windows programs on x64 and Arm64, and runs
the unit tests of the Windows code. It cannot boot a microVM, because the
Windows runners of GitHub have no WHP.

### Requirements on Windows

| Item | Requirement |
| --- | --- |
| Windows | Windows 10 version 2004 (build 19041) or later, or Windows 11. The installer does not start on an older version. |
| Processor | x64 or Arm64, with the virtualisation support of the processor turned on in the firmware settings. In a virtual machine, the host must give nested virtualisation. |
| Windows Hypervisor Platform | The Windows feature "Windows Hypervisor Platform". The installer can turn it on. See [Turn on the Windows Hypervisor Platform](#turn-on-the-windows-hypervisor-platform). |
| Administrator rights | Only for the installer and for the Windows feature. The daemon runs as your user. |
| Desktop app | Optional: the Microsoft Edge WebView2 Runtime. Windows 11 has it. |
| Git | Optional: Git for Windows, for [clone mode](workspaces.md#clone-mode). The installer puts the Git remote helper `git-remote-sandpit.exe` next to `sandpit.exe`. |
| SSH agent | Optional: the OpenSSH agent of Windows (service `ssh-agent`), for [SSH agent forwarding](credentials.md#ssh-agent-forwarding). |

On Windows, the daemon has one backend, `openvmm`. The backend settings
`auto` and `microvm` select it. The backends `gvisor`, `libkrun` and `vz`
need Linux or macOS.

### Install with the installer

The installer is an MSI file for all users of the computer:
`sandpit_<version>_windows_amd64.msi` for x64, and
`sandpit_<version>_windows_arm64.msi` for Arm64.

1. Download the MSI file of your architecture from the
   [releases page](https://github.com/itbm-labs/sandpit/releases).
2. Open the MSI file. Windows asks for administrator rights.
3. Select the features. The installer has these features:

   | Feature | Contents |
   | --- | --- |
   | Sandpit | The `sandpit` command, the daemon and the openvmm backend. The installer always installs this feature. |
   | Sandpit app | The desktop app and a Start menu shortcut. It needs the Microsoft Edge WebView2 Runtime. Without the runtime, the installer stops with an error. |
   | Windows Hypervisor Platform | Turns on the Windows feature "Windows Hypervisor Platform" when it is off. Windows must then restart one time. |

4. When the installer asks for a restart, restart Windows.

The installer puts the files in `%ProgramFiles%\Sandpit`:

| Folder | Contents |
| --- | --- |
| `bin` | `sandpit.exe`, `git-remote-sandpit.exe` (a copy of `sandpit.exe`), `sandpitd.exe`, `sandpit-vmm.exe`, `openvmm.exe`, `sandpit-desktop.exe` and the built-in credential helpers (`sandpit-credential-1password.exe`, `-vault`, `-aws`, `-gcp` and `-azure`). The installer adds this folder to the system `PATH`. |
| `lib\guest\<arch>` | The guest kernel (`vmlinux` on x64, `Image` on Arm64), `sandpit-init` and `mke2fs`. |
| `licenses` | The licences, and the note about the source code of the guest files. |

Keep the files in `%ProgramFiles%\Sandpit`. The AppContainer jail
(`microvm.windows_appcontainer`) can read only folders that all
application packages can read, and Program Files is such a folder.

To install with no questions, run `msiexec` in a terminal with
administrator rights:

```console
> msiexec /i sandpit_<version>_windows_amd64.msi /quiet
```

A silent install stops with an error when the WebView2 Runtime is not
installed. To install without the desktop app, give the other features
with `ADDLOCAL`:

```console
> msiexec /i sandpit_<version>_windows_amd64.msi ADDLOCAL=Core,WHP /quiet
```

### Install with winget

The winget package of Sandpit has the ID `Sandpit.Sandpit`. It installs
the MSI file of your architecture:

```console
> winget install --id Sandpit.Sandpit -e
```

winget installs all features. The installer asks for administrator rights
itself. The feature "Sandpit app" needs the WebView2 Runtime. Without the
runtime, winget stops with an error. Then install without the desktop app:

```console
> winget install --id Sandpit.Sandpit -e --custom ADDLOCAL=Core,WHP
```

### Turn on the Windows Hypervisor Platform

The feature "Windows Hypervisor Platform" of the installer turns on WHP for
you. To turn it on yourself:

1. Open PowerShell as an administrator.
2. Turn on the feature:

   ```console
   > Enable-WindowsOptionalFeature -Online -FeatureName HypervisorPlatform -All
   ```

3. Restart Windows.

You can also select "Windows Hypervisor Platform" in the Windows dialog
"Turn Windows features on or off".

The line `whp` of `sandpit doctor` shows if the hypervisor runs. WHP can
be on while the hypervisor does not run. Then turn on the virtualisation
support of the processor (Intel VT-x or AMD-V) in the firmware settings.

### Start the daemon on Windows

Start the daemon as your user. Do not use a terminal with administrator
rights:

```console
> sandpit daemon start
```

To start the daemon when you sign in to Windows, open the desktop app. In
the settings, go to "Start at login" and select "Install the service". The
app then writes the start-up entry `Sandpit Daemon` in the `Run` key of
your user (`HKCU\Software\Microsoft\Windows\CurrentVersion\Run`). The
installer does not write this entry.

The daemon listens on a named pipe of your user:
`\\.\pipe\sandpitd-<SID>-<hash>`. The access list of the pipe gives
access only to your user and to LocalSystem. Windows refuses connections
from other computers.

To stop the daemon, use `sandpit daemon stop`. After you change
`policy.yaml` or `settings.yaml`, tell the daemon to read the files again:

```console
> sandpit daemon reload
```

A stop or a restart of the daemon does not stop the sandboxes. The helper
of each sandbox has its own job object, and a new daemon finds the helpers
again.

The daemon keeps its files in `%LOCALAPPDATA%\sandpit`. The settings and
the policy are in `config`, and the templates and the sandboxes are in
`data`. The log is `state\sandpitd.log`.

### Check the host on Windows

Run `sandpit doctor`:

```console
> sandpit doctor
```

On Windows, doctor does not do the checks of the Linux backends. These
lines are for Windows:

| Line | Check |
| --- | --- |
| `whp` | WHP is installed, and the hypervisor runs. |
| `daemon` | The daemon answers. |
| `pipe` | The named pipe of the daemon, and the user of the daemon. |
| `backend openvmm` | The daemon booted a test VM in the jail of a helper. |
| `openvmm` | The `openvmm.exe` program that the daemon uses, and its version. |
| `guest kernel` | The guest kernel that the daemon uses. |
| `jail` | The jail of each helper: a restricted token and a job object, and the AppContainer when it is on. |
| `git helper` | `git-remote-sandpit.exe` is a copy of this `sandpit.exe`. |
| `secret store` | The Credential Manager, or the secret file. See [Secret store](credentials.md#secret-store). |

When the line `backend openvmm` shows `helper-jail` as a limited feature,
the AppContainer is off. Set `microvm.windows_appcontainer: true` in
`settings.yaml` for the stronger jail. See the
[settings](configuration.md#keys).

To check the helper without the daemon, run its probe. The probe checks
WHP and `openvmm.exe`, boots a test VM, and writes one JSON object. Empty
`whp`, `openvmm` and `boot` fields tell that the checks passed. Outside the
daemon, the probe has no jail, so the field `jail` shows an error:

```console
> $dir = "$env:TEMP\ovprobe"
> New-Item -ItemType Directory -Path $dir | Out-Null
> sandpit-vmm openvmm --probe --dir $dir --kernel "$env:ProgramFiles\Sandpit\lib\guest\amd64\vmlinux" --openvmm "$env:ProgramFiles\Sandpit\bin\openvmm.exe"
```

On Arm64, the kernel is `lib\guest\arm64\Image`. Remove the folder after
the probe.

### Limits on Windows

- The daemon uses the manual proxy of the Windows proxy settings of your
  user when `network.upstream_proxy` and the proxy variables are not set.
  It reads these settings again each 30 seconds. It ignores a setup script
  (PAC), the automatic detection of a proxy (WPAD) and SOCKS proxies.
- The workspace has some limits on Windows. See
  [Workspaces on Windows](workspaces.md#workspaces-on-windows).
- By default, SSH agent forwarding uses the pipe of the OpenSSH agent of
  Windows. See
  [The SSH agent of the host on Windows](credentials.md#the-ssh-agent-of-the-host-on-windows).

### Update Sandpit on Windows

Install the new MSI file, or run `winget upgrade --id Sandpit.Sandpit -e`.
The installer replaces the old version. It does not stop the daemon or the
sandboxes. Files that are in use can stay in use until Windows restarts.
The installer can then ask for a restart.

After the update, do one of these steps:

- When the installer asks for a restart, restart Windows.
- Else restart the daemon:

  ```console
  > sandpit daemon restart
  ```

A pre-release and its final release have the same version number in
Windows. The installer of the final release replaces the pre-release.

### Remove Sandpit on Windows

1. Quit the desktop app, because it uses the daemon.

2. Remove your sandboxes, templates, secrets, settings and logs, and the
   start-up entry of the daemon. The command shows what goes, and asks one
   question. See [What the command removes](#what-the-command-removes).

   ```console
   > sandpit uninstall
   ```

3. Remove the programs in the Apps page of the Windows settings, or with
   winget:

   ```console
   > winget uninstall --id Sandpit.Sandpit -e
   ```

The removal of Sandpit does not turn off WHP. Other programs can need it.
To turn it off, run
`Disable-WindowsOptionalFeature -Online -FeatureName HypervisorPlatform` in
PowerShell as an administrator, then restart Windows.

## Install from a package

There is no release yet, so these steps work only after the first release.
Until then, use [Install from source](#install-from-source).

There are two ways to install a package:

- From the [package repository](#install-from-the-package-repository). `apt` or
  `dnf` then also installs each new version.
- From a file, as in the steps below. You install each new version yourself.
  Verify the signed `checksums.txt` before you install the file.

To install a file:

1. Go to the [releases page](https://github.com/itbm-labs/sandpit/releases).
2. Download the package for your system and the files `checksums.txt` and
   `checksums.txt.sigstore.json`.
3. Verify the files. See [Verify a release](#verify-a-release).
4. Install the package on Debian or Ubuntu:

   ```console
   $ sudo apt install ./sandpit_0.1.0_amd64.deb
   ```

5. Or install the package on Fedora or RHEL:

   ```console
   $ sudo dnf install ./sandpit-0.1.0-1.x86_64.rpm
   ```

6. Add subordinate IDs if your user has none. See
   [Add subordinate IDs](#add-subordinate-ids).
7. Start the daemon. See [Start the daemon](#start-the-daemon).

The installation does not start the daemon: it runs as your user, and the
package manager runs as root.

The package installs these files:

| Path | Contents |
| --- | --- |
| `/usr/bin/sandpit` | The CLI. |
| `/usr/bin/sandpitd` | The daemon. |
| `/usr/bin/git-remote-sandpit` | A link to `sandpit`: the Git remote helper of clone mode. Git runs it for a remote URL that starts with `sandpit::`. |
| `/usr/bin/sandpit-credential-1password`, `-vault`, `-aws`, `-gcp` and `-azure` | The built-in credential helpers. The daemon finds them next to `sandpitd`. Each helper runs the command-line tool of a password manager or a secret manager. The package does not include these tools. See [Built-in helpers](credentials.md#built-in-helpers). |
| `/usr/lib/sandpit/sandpit-vmm` | The helper process of each sandbox. |
| `/usr/lib/sandpit/sandpit-init` | The guest agent. It is PID 1 in each sandbox. |
| `/usr/lib/sandpit/runsc` and `/usr/lib/sandpit/gvisor-bin/` | gVisor `runsc` and its helper binaries. |
| `/usr/lib/sandpit/libkrun.so.1` | libkrun, the virtual machine monitor of the libkrun backend. |
| `/usr/lib/sandpit/libkrunfw.so.5` | The guest kernel of the microVM backends, in a library for libkrun. |
| `/usr/lib/sandpit/guest/<arch>/mke2fs` | A static `mke2fs` for the guest. The microVM guest uses it to make the file system of its disk. `<arch>` is `amd64` or `arm64`. |
| `/usr/lib/systemd/user/sandpitd.service` | The systemd user unit. |
| `/usr/share/sandpit/apparmor/sandpit` | The AppArmor profiles. The package copies them to `/etc/apparmor.d/sandpit` when the host has AppArmor 4.0 or later. |
| `/usr/share/doc/sandpit/` | This documentation and the licence. |

The package also installs shell completion for Bash, Zsh and fish, and the man
pages. There is one page for each command, for example `man sandpit-run`, and
the page `man sandpitd` for the daemon.

The `.deb` package needs `libc6` 2.34 or later and `libgcc-s1`. The `.rpm`
package needs `glibc` 2.34 or later and `libgcc`. libkrun needs
`libgcc_s.so.1`.

### Install from the package repository

The repository exists when the
[latest release](https://github.com/itbm-labs/sandpit/releases/latest) has the
file `sandpit.sources`. GitHub serves it with the files of the release. It has
only final releases, and also the packages of the desktop app. A key of the
project signs the lists of the packages and the `.rpm` packages.

On Debian and Ubuntu:

1. Add the repository. The file also has the public key, and `apt` uses this key
   only for Sandpit:

   ```console
   $ sudo curl -fsSL -o /etc/apt/sources.list.d/sandpit.sources \
       https://github.com/itbm-labs/sandpit/releases/latest/download/sandpit.sources
   ```

2. Install the package:

   ```console
   $ sudo apt update
   $ sudo apt install sandpit
   ```

On Fedora and RHEL:

1. Add the repository:

   ```console
   $ sudo curl -fsSL -o /etc/yum.repos.d/sandpit.repo \
       https://github.com/itbm-labs/sandpit/releases/latest/download/sandpit.repo
   ```

2. Install the package. `dnf` shows the fingerprint of the key and asks one
   time if you trust it. Compare it with the fingerprint of
   `packaging/release/packages.asc` in the Sandpit repository:

   ```console
   $ sudo dnf install sandpit
   ```

Then add subordinate IDs and start the daemon, as in the steps 6 and 7 above.

### Install on Arch Linux

A release can have the package `sandpit-bin` in the
[Arch User Repository](https://aur.archlinux.org/packages/sandpit-bin) (AUR). It
installs the files of the `.deb` package. When the page exists, install it with
an AUR helper, or with `makepkg`:

```console
$ git clone https://aur.archlinux.org/sandpit-bin.git
$ cd sandpit-bin
$ makepkg -si
```

## Install with Nix

The repository has a Nix flake for Linux on x86-64 and Arm64. It builds
Sandpit from source, so you can use it with no release. The package has the
gVisor backend with `runsc`. It does not have the files of the libkrun backend.

To install Sandpit into your profile, with the features `nix-command` and
`flakes` of Nix on:

```console
$ nix profile add github:itbm-labs/sandpit
$ sandpit daemon start
```

The host must have `newuidmap` and `newgidmap`, and subordinate IDs for your
user. See [Add subordinate IDs](#add-subordinate-ids). On Ubuntu 23.10 and
later, use the `.deb` package: the AppArmor profile does not know the programs
in `/nix/store`.

On NixOS, use the module of the flake. It adds the subordinate IDs, and it runs
the daemon as a user service of each user in the list:

```nix
{
  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";
  inputs.sandpit.url = "github:itbm-labs/sandpit";

  outputs = { nixpkgs, sandpit, ... }: {
    nixosConfigurations.my-host = nixpkgs.lib.nixosSystem {
      modules = [
        ./configuration.nix
        sandpit.nixosModules.default
        {
          services.sandpit.enable = true;
          services.sandpit.users = [ "alice" ];
        }
      ];
    };
  };
}
```

After an update, run `sandpit daemon restart`. The sandboxes keep running.

## Install from the tarball

There is no release yet. Until then, use
[Install from source](#install-from-source).

The tarball has the binaries in one folder: `sandpit`, `sandpitd`,
`sandpit-vmm`, `sandpit-init` and the five built-in credential helpers
`sandpit-credential-<name>`. It also has the link `git-remote-sandpit` to
`sandpit`. The daemon finds `sandpit-vmm`, `sandpit-init` and the
credential helpers next to its own binary. Keep them in the same folder as
`sandpitd`. The files of the libkrun backend are in the `lib/sandpit`
folder of the tarball. For the folders where the daemon looks for them,
see [The files of the libkrun backend](#the-files-of-the-libkrun-backend).
The tarball does not contain `runsc`.

1. Download `sandpit_0.1.0_linux_amd64.tar.gz` (or `_arm64`) and verify it.
   See [Verify a release](#verify-a-release).
2. Extract the tarball:

   ```console
   $ tar -xzf sandpit_0.1.0_linux_amd64.tar.gz
   ```

3. Copy the binaries to a folder in your `PATH`, for example `~/.local/bin`:

   ```console
   $ install -m 0755 sandpit_0.1.0_linux_amd64/sandpit* ~/.local/bin/
   ```

   Then add the Git remote helper of clone mode in the same folder:

   ```console
   $ ln -sf sandpit ~/.local/bin/git-remote-sandpit
   ```

4. Install `runsc`. See [Install gVisor runsc](#install-gvisor-runsc).
5. Optional: for the libkrun backend, install the two libraries in
   `/usr/lib/sandpit`:

   ```console
   $ sudo install -D -m 0644 sandpit_0.1.0_linux_amd64/lib/sandpit/libkrun.so.1 \
       /usr/lib/sandpit/libkrun.so.1
   $ sudo install -D -m 0644 sandpit_0.1.0_linux_amd64/lib/sandpit/libkrunfw.so.5 \
       /usr/lib/sandpit/libkrunfw.so.5
   ```

6. Optional: for the libkrun backend, install `mke2fs`. On Arm64, use
   `arm64` in place of `amd64`:

   ```console
   $ sudo install -D -m 0755 sandpit_0.1.0_linux_amd64/lib/sandpit/guest/amd64/mke2fs \
       /usr/lib/sandpit/guest/amd64/mke2fs
   ```

7. Install the systemd user unit. Change the path of `ExecStart` to the path
   of `sandpitd`:

   ```console
   $ mkdir -p ~/.config/systemd/user
   $ sed "s|/usr/bin/sandpitd|$HOME/.local/bin/sandpitd|" \
       sandpit_0.1.0_linux_amd64/packaging/systemd/sandpitd.service \
       > ~/.config/systemd/user/sandpitd.service
   ```

8. Optional: install the shell completion and the man pages:

   ```console
   $ mkdir -p ~/.local/share
   $ cp -r sandpit_0.1.0_linux_amd64/share/. ~/.local/share/
   ```

   Bash and fish find the completion there. For Zsh, add this line to
   `~/.zshrc`, before the line with `compinit`:

   ```zsh
   fpath+=(~/.local/share/zsh/site-functions)
   ```

9. Start the daemon. See [Start the daemon](#start-the-daemon).

Use `install` and not `cp` for the files of a new version. `install`
replaces each file with a new file. `cp` writes into the old file. A
running sandbox uses `sandpit-init` and the libkrun files, so it can stop
when `cp` changes them.

## Install from source

1. Install Go (the version in `go.mod`), GNU make, Git and a C compiler
   with the glibc headers. `sandpit-vmm` uses cgo. On Debian and Ubuntu,
   install `build-essential`. On Fedora and RHEL, install `gcc` and
   `glibc-devel`.
2. Get the source code:

   ```console
   $ git clone https://github.com/itbm-labs/sandpit.git
   $ cd sandpit
   ```

3. Build the binaries:

   ```console
   $ make build
   ```

4. Install the binaries and the systemd user unit:

   ```console
   $ sudo make install
   ```

   This command installs `sandpit`, `sandpitd`, the built-in credential
   helpers and the link `git-remote-sandpit` in `/usr/local/bin`,
   `sandpit-vmm` and `sandpit-init` in `/usr/lib/sandpit`, and the user
   unit in `/usr/local/lib/systemd/user`.

5. Optional: for the libkrun backend, build the guest artefacts. See
   [packaging/guest/README.md](../packaging/guest/README.md). Then install
   them with the binaries. `GUEST_DIR` is the output folder of the build
   scripts. It has one subfolder for each architecture, for example
   `out/amd64`:

   ```console
   $ sudo make install GUEST_DIR=out
   ```

   This command also installs `libkrun.so.1` and `libkrunfw.so.5` in
   `LIBDIR` (default `/usr/lib/sandpit`), and `mke2fs` in
   `LIBDIR/guest/<arch>`. For the folders where the daemon looks for these
   files, see
   [The files of the libkrun backend](#the-files-of-the-libkrun-backend).

6. Install `runsc`. See [Install gVisor runsc](#install-gvisor-runsc).
7. Install `newuidmap` and `newgidmap`: the package `uidmap` on Debian and
   Ubuntu, or `shadow-utils` on Fedora and RHEL. Then add subordinate IDs if
   your user has none. See [Add subordinate IDs](#add-subordinate-ids).
8. On Ubuntu 23.10 and later, install the AppArmor profile, and change its
   path of `sandpitd` to `/usr/local/bin/sandpitd`. See
   [AppArmor on Ubuntu](#apparmor-on-ubuntu).
9. Start the daemon. See [Start the daemon](#start-the-daemon).
10. Run `sandpit doctor`. See [Check the host](#check-the-host).

`make install` replaces each file in `LIBDIR` by rename. A running sandbox
keeps the old file.

To install in your home folder with no `sudo`, put all binaries in one
folder:

```console
$ make install PREFIX=$HOME/.local LIBDIR=$HOME/.local/bin \
    SYSTEMD_USER_DIR=$HOME/.config/systemd/user
```

### Install the SDKs from source

Sandpit has SDKs for TypeScript and Python. The npm package
`sandpit-sdk` and the PyPI package `sandpit-sdk` are not published yet.
Build and install them from the source folder. See
[Install the SDKs](sdks.md#install-the-sdks) for the commands. For the Go
SDK, see [Go SDK](api.md#go-sdk).

- The TypeScript SDK needs Node.js 20.18.1 or later.
- The Python SDK needs Python 3.11 or later. Its import name is
  `sandpit_sdk`.
- The SDKs read `SANDPIT_HOST`, `SANDPIT_TOKEN`, `SANDPIT_TLS_BUNDLE` and
  `SANDPIT_SSH_COMMAND`, as the CLI does. They do not read the saved hosts
  of `sandpit host add`. See
  [Connect to a daemon](sdks.md#connect-to-a-daemon).

### Change the default base template

The official agent templates build on the base template
`ghcr.io/itbm-labs/sandpit/base:1` (see [Templates](templates.md#agent-templates-on-first-use)).
A packager or a mirror can change this default at build time. Add this
flag to the `-ldflags` of the Go build of `sandpit` and of `sandpitd`, with
the same value for both:

```text
-X github.com/itbm-labs/sandpit/templates.defaultBaseImage=registry.example.com/mirror/sandpit-base:1
```

- The value must be a registry reference. The image must have Docker
  Engine with Buildx, as the base template has.
- A binary with a value that is not valid stops at start with an error.
- The setting `templates.base_image` changes the base template at run time
  (see [Configuration](configuration.md)).

## Install gVisor runsc

The packages contain `runsc`. For a tarball or a source install, install it
yourself.

The daemon looks for `runsc` in this sequence:

1. The path in `runsc.path` of [settings.yaml](configuration.md). If this
   key is set, the daemon looks nowhere else.
2. `runsc` in the `PATH` of the daemon.
3. `/usr/lib/sandpit/runsc`.
4. `/usr/local/bin/runsc`.

The `gvisor-bin` folder of the gVisor release must be next to `runsc`. The
daemon skips a `runsc` with no `gvisor-bin` folder, for example an older
gVisor package of the distribution in `/usr/bin`, and takes the next one.
`sandpit doctor` shows the `runsc` that the daemon uses.

The script `scripts/fetch-runsc.sh` downloads the gVisor release that
Sandpit is tested with. It checks the SHA-512 of the download.

1. Download the release for your host:

   ```console
   $ scripts/fetch-runsc.sh -a host /tmp/gvisor
   ```

2. Install `runsc` and its helper folder side by side:

   ```console
   $ sudo install -d /usr/lib/sandpit
   $ sudo cp -r /tmp/gvisor/amd64/runsc /tmp/gvisor/amd64/gvisor-bin /usr/lib/sandpit/
   ```

`runsc` needs the `gvisor-bin` folder next to it. Keep the two together.

## Add subordinate IDs

The gVisor backend runs with no root. The daemon makes a user namespace for
each sandbox, and it maps a range of subordinate IDs into it. Your user
needs one range of at least 65536 IDs in each file. Two smaller ranges do
not add up, and the range must not hold your own user ID (in
`/etc/subuid`) or group ID (in `/etc/subgid`). `sandpit doctor` checks
this.

1. Look for your user in the files:

   ```console
   $ grep "^$(id -un):" /etc/subuid /etc/subgid
   ```

2. If a file has no line for your user, run `sandpit doctor`. The hint of
   the check `subuid` or `subgid` has the command that adds a range. Doctor
   reads the two files and selects a range that no other user has.

3. Run the command of the hint, for example:

   ```console
   $ sudo usermod --add-subuids 100000-165535 --add-subgids 100000-165535 "$(id -un)"
   ```

   Do not use a range that another user has. The two users could then use
   the files of the sandboxes of each other.

4. Restart the daemon if it runs:

   ```console
   $ sandpit daemon restart
   ```

## AppArmor on Ubuntu

Ubuntu 23.10 and later restrict unprivileged user namespaces with the
sysctl `kernel.apparmor_restrict_unprivileged_userns`. The gVisor backend
needs user namespaces. The libkrun backend of a daemon that does not run as
root also needs them: the daemon starts the helper of each microVM in new
user and network namespaces. An AppArmor profile permits them for
`sandpitd`, `sandpit-vmm` and `runsc`. The profile does not confine these
programs.

The `.deb` package installs and loads the profile when the host has
AppArmor 4.0 or later. For a tarball or a source install, install the
profile yourself:

1. Copy the profile:

   ```console
   $ sudo install -m 0644 packaging/apparmor/sandpit /etc/apparmor.d/sandpit
   ```

2. If the binaries are not in `/usr/bin` and `/usr/lib/sandpit`, edit the
   paths in `/etc/apparmor.d/sandpit`.
3. Load the profile:

   ```console
   $ sudo apparmor_parser -r /etc/apparmor.d/sandpit
   ```

4. Run `sandpit doctor` to check the result.

Do not turn off the restriction for the full host. The profile is the safer
solution.

## Prepare the host for the libkrun backend

The libkrun backend runs each sandbox in a microVM with its own Linux
kernel. The backend `auto` selects it when it works on the host. The
backend needs `/dev/kvm`, the files of the libkrun backend, and on Ubuntu
the AppArmor profile (see [AppArmor on Ubuntu](#apparmor-on-ubuntu)).

1. Make sure that the host has `/dev/kvm`:

   ```console
   $ ls -l /dev/kvm
   ```

   If the file does not exist, turn on hardware virtualisation in the
   firmware of the host. In a virtual machine, turn on nested
   virtualisation. Then load the module `kvm_intel` or `kvm_amd`.

2. Add your user to the `kvm` group:

   ```console
   $ sudo usermod -aG kvm "$(id -un)"
   ```

3. Log out and log in again. With lingering on (see
   [Start the daemon](#start-the-daemon)), restart the host. The systemd
   user manager keeps the old groups until it stops.
4. Run `sandpit doctor`. The line `backend libkrun` must show `available`.
   The line `libkrun` shows the library and the guest kernel that the
   daemon uses.

### The files of the libkrun backend

| File | Use |
| --- | --- |
| `sandpit-vmm` | The helper of each microVM. It loads libkrun. |
| `sandpit-init` | The guest agent. It is PID 1 in each microVM. |
| `libkrun.so.1` | libkrun, the virtual machine monitor. |
| `libkrunfw.so.5` | The guest kernel, in a library for libkrun. |
| `guest/<arch>/mke2fs` | A static `mke2fs`. Each microVM uses it to make the file system of its disk at its first start. |

The daemon finds `sandpit-vmm` and `sandpit-init` next to its own binary,
then in `PATH`, then in the folder of the libraries.

The daemon looks for `libkrun.so.1` in these folders, and uses the first
folder that has it:

1. The folder of `sandpitd`.
2. `lib/sandpit` in the folder of `sandpitd`, as in the tarball.
3. `../lib/sandpit` from the folder of `sandpitd`, for example
   `~/.local/lib/sandpit` for `~/.local/bin/sandpitd`.
4. `/usr/lib/sandpit`, as in the packages.

The daemon uses `libkrunfw.so.5` and `guest/<arch>/mke2fs` of the same
folder. For a development build, the settings `microvm.libkrun_path` and
`microvm.kernel_path` give other libraries. See
[Configuration](configuration.md#keys).

## Start the daemon

Run the daemon as a systemd user service. Do not run it as root. A root
daemon gives the sandbox no user namespace, so root in the sandbox makes
files that belong to root on the host, also setuid programs, in the
workspace and in the mounts. `sandpit doctor` then shows `file-ownership`
as a limited feature. See [File ownership](workspaces.md#file-ownership).

1. Tell systemd about the new unit. After the installation of a package, this
   step is not necessary:

   ```console
   $ systemctl --user daemon-reload
   ```

2. Enable and start the daemon:

   ```console
   $ systemctl --user enable --now sandpitd
   ```

3. Check the state of the daemon:

   ```console
   $ systemctl --user status sandpitd
   ```

4. To keep sandboxes running after you log out, enable lingering:

   ```console
   $ loginctl enable-linger "$(id -un)"
   ```

Without lingering, systemd stops your user services, and the sandboxes,
when your last session ends.

If the daemon does not run, the CLI starts it when a command needs it. It
uses the systemd unit when the unit is installed. See
[Daemon](concepts.md#daemon).

The daemon writes its log to `~/.local/state/sandpit/sandpitd.log`. To read
it, use `sandpit daemon logs`. `journalctl --user -u sandpitd` shows the
errors that stop the daemon at start, and `sandpit daemon start` shows the
last one.

After you change `policy.yaml` or `settings.yaml`, run
`sandpit daemon reload`. The daemon reads the files again, and the command
shows the errors. `systemctl --user reload sandpitd` sends `SIGHUP` to the
daemon. It does the same, but only the daemon log shows the errors.

A stop or a restart of the daemon does not stop the sandboxes. Each sandbox
has its own helper process, and a new daemon finds the helpers again. To
stop a sandbox, use `sandpit stop`. To restart the daemon, use
`sandpit daemon restart`.

On a host with no systemd user session, use the CLI:

```console
$ sandpit daemon start
$ sandpit daemon status
```

## Check the host

Run `sandpit doctor` after the install:

```console
$ sandpit doctor
```

The command checks these items:

- the gVisor backend: `runsc` and its `gvisor-bin` folder, user
  namespaces, the subordinate ID ranges, and the setuid bit or the file
  capabilities of `newuidmap` and `newgidmap`,
- the AppArmor restriction of user namespaces, and the Sandpit AppArmor
  profile,
- access to `/dev/kvm`, for the libkrun backend. When the libkrun backend
  works, the line `libkrun` shows the library and the guest kernel that the
  daemon uses,
- `git` and the Git remote helper `git-remote-sandpit`, for clone mode.
  A missing item gives a warning, not a failure,
- the free disk space for the data folder. Below 10 GiB it gives a
  warning, and a full disk is a failure. See
  [The disk of the host is full](troubleshooting.md#the-disk-of-the-host-is-full),
- the daemon, its backends and their resource limits,
- the secret store (the keychain, or the file fallback),
- the SSH agent of the host: the socket that the daemon forwards to
  sandboxes, where the daemon found it, and the public keys of the agent.
  See [SSH agent forwarding](credentials.md#ssh-agent-forwarding),
- the registry mirror: on or off, its address, and the size of its cache.
  A mirror that is on in the settings but does not work gives a warning.
  See [Registry mirror](templates.md#registry-mirror).

For each problem, it shows a hint. For the lines on Windows, see
[Check the host on Windows](#check-the-host-on-windows).

## The first run of an agent

The base template `ghcr.io/itbm-labs/sandpit/base:1` is published and signed. The
agent templates are not published. The first `sandpit run AGENT` builds
the template of the agent on your computer, from the base template. This
happens once for each Sandpit version.

- The first build downloads the base template: 1.47 GB for `linux/amd64`,
  and 5.72 GB on the disk when it is unpacked.
- A build takes some minutes. The builder sandbox needs about 9 GB of free
  disk until the build ends.
- The network policy must allow the hosts of the build: Docker Hub, and
  `registry.npmjs.org` or `prod.download.cli.kiro.dev`. The `balanced`
  preset does not allow `prod.download.cli.kiro.dev`. See
  [Network hosts of the build](templates.md#network-hosts-of-the-build).

To change an agent template, see
[Customise an agent template](templates.md#customise-an-agent-template).

## Install the desktop app

The desktop app is optional. It is a client of the daemon, as the CLI is.
It shows the sandboxes, the network policy, the secrets and the templates,
and it asks you to approve connections. For the steps and the screens,
see [The desktop app](desktop.md).

The app is in the code, but the releases have no desktop files yet. The
project publishes them when the app is ready.

| System | Release files | Requirements |
| --- | --- | --- |
| Debian and Ubuntu | `sandpit-desktop_<version>_<arch>.deb` | The `sandpit` package of the same version, glibc 2.34 or later, `libgtk-4-1` and `libwebkitgtk-6.0-4`. Ubuntu 24.04 and later have them. Ubuntu 22.04 does not have WebKitGTK 6.0. |
| Fedora | The `sandpit-desktop` `.rpm` package | The `sandpit` package of the same version, GTK 4 and WebKitGTK 6.0. Fedora 40 and later have them. RHEL 9 does not have WebKitGTK 6.0. |
| Other Linux distributions | `sandpit-desktop_<version>_linux_<arch>.tar.gz`, for your user only | The CLI and the daemon of the same release, GTK 4 and WebKitGTK 6.0. |
| macOS | `Sandpit_<version>_darwin_arm64.dmg` for Apple silicon and `Sandpit_<version>_darwin_amd64.dmg` for Intel Macs, with `Sandpit.app` | macOS 13 or later. The app bundle holds the CLI and the daemon. |
| Windows | The feature "Sandpit app" of the MSI installer | The Microsoft Edge WebView2 Runtime. See [Install with the installer](#install-with-the-installer). |

The `.deb` and `.rpm` packages install these files:

| Path | Contents |
| --- | --- |
| `/usr/bin/sandpit-desktop` | The app. |
| `/usr/share/applications/io.github.itbm_labs.sandpit.desktop.desktop` | The menu entry. |
| `/usr/share/metainfo/io.github.itbm_labs.sandpit.desktop.metainfo.xml` | The description for software centres. |
| `/usr/share/icons/hicolor/*/apps/` | The icons. |

To install the package on Debian or Ubuntu, install the `sandpit` package
first. Then install the app package of the same version:

```console
$ sudo apt install ./sandpit-desktop_<version>_amd64.deb
```

The app keeps its settings in `<config>/desktop.yaml`. See
[The settings of the desktop app](configuration.md#the-settings-of-the-desktop-app).

## Verify a release

Each release has `checksums.txt` and a keyless cosign signature of it,
`checksums.txt.sigstore.json`. The release workflow of the repository makes
the signature. You need [cosign](https://docs.sigstore.dev/cosign/system_config/installation/).

1. Verify the signature of `checksums.txt`:

   ```console
   $ cosign verify-blob \
       --bundle checksums.txt.sigstore.json \
       --certificate-identity-regexp '^https://github.com/itbm-labs/sandpit/\.github/workflows/release\.yml@refs/tags/v' \
       --certificate-oidc-issuer https://token.actions.githubusercontent.com \
       checksums.txt
   ```

2. Verify the files that you downloaded:

   ```console
   $ sha256sum --ignore-missing -c checksums.txt
   ```

   On macOS, use this command:

   ```console
   $ shasum -a 256 --ignore-missing -c checksums.txt
   ```

Each file in `checksums.txt` also has a build provenance attestation. It
tells which commit and which workflow run made the file. GitHub stores the
attestations. To check a file, you need the
[GitHub CLI](https://cli.github.com/) with a login. Give the name of the
file that you downloaded:

```console
$ gh attestation verify sandpit_0.1.0_amd64.deb --repo itbm-labs/sandpit \
    --signer-workflow itbm-labs/sandpit/.github/workflows/release.yml
```

The command fails when the release workflow of Sandpit did not make the
file. Do not use the file then.

Each release also has an SBOM (`.sbom.json`, SPDX format) for each archive
and package. It lists the Go modules of the programs, and gVisor, libkrun, the
guest kernel and e2fsprogs.

You can also build the files of a release again and compare them. See
[Reproducible builds](dev/releasing.md#reproducible-builds).

Each release also has `sandpit-guest-src_<version>.tar`. It has the
complete source code of the Linux kernel, libkrunfw and e2fsprogs, the
kernel configuration of each architecture and the build scripts. The
files of the guest are under the GNU GPL and LGPL. See the `NOTICE` file
and the `README` file in the archive.

## Update Sandpit

Only the latest release gets security fixes. With the
[package repository](#install-from-the-package-repository), `apt upgrade` and
`dnf upgrade` install new versions. Without it, watch the
[releases page](https://github.com/itbm-labs/sandpit/releases).

1. Install the new version with your package manager. Without the repository,
   download and verify the new package first, as in
   [Install from a package](#install-from-a-package).
2. Restart the daemon:

   ```console
   $ sandpit daemon restart
   ```

Until the restart, the old daemon runs, and the CLI shows a warning. The
package also names the users whose daemon is still the old one. It does not
restart a daemon itself, because a daemon can be in the middle of a build of a
template.

The sandboxes keep running during the update. The package manager
replaces each file by rename, so a running sandbox keeps the old files. A
sandbox that you start after the update uses the new helper, guest agent
and libkrun files.

For the AUR package, update it as you installed it. For a Nix profile, run
`nix profile upgrade sandpit`. Then do step 2.

For a tarball install, install the new files with `install`, as in
[Install from the tarball](#install-from-the-tarball). Do not use `cp`.

On Windows, see [Update Sandpit on Windows](#update-sandpit-on-windows).
For Homebrew, see [Install with Homebrew](#install-with-homebrew).

An update can change the default runtime folder. On macOS, the folder moved
from `$TMPDIR/sandpit-<uid>` to `~/.sandpit/run`, because macOS removes old
files from the temporary folder. After such an update:

- The new CLI cannot use the daemon of the earlier version. Each command
  gives an error until you restart the daemon with `sandpit daemon restart`.
- The sandboxes keep running. The new daemon finds them in the earlier
  folder. A sandbox uses the new folder after its next start.

A new Sandpit version can change the official agent templates. The first
`sandpit run` or `sandpit create` of each agent after the update then builds
the new template once. Existing sandboxes keep their template. See
[Names of the official templates](templates.md#names-of-the-official-templates).

## Remove Sandpit

On Windows, see [Remove Sandpit on Windows](#remove-sandpit-on-windows).

1. Quit the desktop app, because it uses the daemon.

2. Remove your sandboxes, templates, secrets, settings and logs, and the
   user service of the daemon. The command shows what goes, and asks one
   question:

   ```console
   $ sandpit uninstall
   ```

3. Remove the package. The package manager also removes the package of the
   desktop app, because it needs the `sandpit` package:

   ```console
   $ sudo apt remove sandpit
   ```

   On Fedora or RHEL, use `sudo dnf remove sandpit`. For the AUR package, use
   `sudo pacman -R sandpit-bin`. For a Nix profile, use
   `nix profile remove sandpit`. For a tarball install or a source install, see
   [Remove the files of a tarball or a source install](#remove-the-files-of-a-tarball-or-a-source-install).

To remove only the package and keep your data, stop your sandboxes with
`sandpit stop`, run `systemctl --user disable --now sandpitd`, and do step 3. On
macOS, use `sandpit daemon stop`.

The package stops the daemons of all users when you remove it. It names the
users that have running sandboxes. It does not stop these sandboxes, and it
keeps the data of all users.

### What the command removes

`sandpit uninstall` removes:

- the sandboxes and their disks, also the changes of review mode that you did
  not apply, and the commits of clone mode that you did not fetch
- the templates, the kits and their volumes, and the cache of the registry
  mirror
- the secrets of the daemon and the credentials of the saved hosts, also the
  ones in the keychain
- the settings, the network policy, your hooks, the API tokens and the logs
- the user service of the daemon
- the `Include` line of `sandpit editor` in `~/.ssh/config`
- the [folders of Sandpit](configuration.md#files-and-folders)

It does not change the folders of your projects. It does not remove the
programs, the subordinate IDs and the organisation policy, because these need
root. At its end, it tells how to remove the programs.

- To see the list with no change, use `--dry-run`.
- To remove everything with no question, use `-f`.
- `sandpit reset --all` does the same as `sandpit uninstall`.
- When a sandbox does not stop, the command stops and removes no other files.
- When a [variable](configuration.md#change-the-folders) such as
  `SANDPIT_DATA_DIR` names a folder, the command removes only the files of
  Sandpit in that folder. It then does not remove the user service, because
  the service can belong to the daemon of the default folders.

Do not remove the data folder with `rm`. On the gVisor backend, the files that
the guest makes as root belong to your subordinate IDs, and your user cannot
remove them. `sandpit uninstall` removes them with the correct IDs.

### Remove the files of a tarball or a source install

There is no package to remove. Remove the files yourself.

For a source install, run this command in the source folder. Give the
same `PREFIX`, `LIBDIR` and `SYSTEMD_USER_DIR` as for `make install`:

```console
$ sudo make uninstall
```

`make uninstall` does not remove `runsc` and `gvisor-bin`. Remove them as
in step 4 below. Also do step 5 if you installed the AppArmor profile.

For a tarball install, remove the files that you copied:

1. Remove the binaries, the credential helpers and the Git remote helper:

   ```console
   $ rm -f ~/.local/bin/sandpit ~/.local/bin/sandpitd ~/.local/bin/sandpit-vmm \
       ~/.local/bin/sandpit-init ~/.local/bin/sandpit-credential-* \
       ~/.local/bin/git-remote-sandpit
   ```

2. Remove the systemd user unit:

   ```console
   $ rm -f ~/.config/systemd/user/sandpitd.service
   $ systemctl --user daemon-reload
   ```

3. Remove the shell completion and the man pages, if you installed them:

   ```console
   $ rm -f ~/.local/share/bash-completion/completions/sandpit \
       ~/.local/share/zsh/site-functions/_sandpit \
       ~/.local/share/fish/vendor_completions.d/sandpit.fish \
       ~/.local/share/man/man1/sandpit.1.gz ~/.local/share/man/man1/sandpit-*.1.gz \
       ~/.local/share/man/man8/sandpitd.8.gz
   ```

4. Remove the files in `/usr/lib/sandpit`: `runsc`, `gvisor-bin` and the
   files of the libkrun backend. Do this step only when no package of
   Sandpit is installed, because the package owns this folder:

   ```console
   $ sudo rm -rf /usr/lib/sandpit
   ```

5. If you installed the AppArmor profile yourself, remove it:

   ```console
   $ sudo apparmor_parser -R /etc/apparmor.d/sandpit
   $ sudo rm -f /etc/apparmor.d/sandpit
   ```
