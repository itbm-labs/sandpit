# Install Sandpit

This page tells you how to install Sandpit, prepare the host for the gVisor
and libkrun backends, and start the daemon.

> **There is no final release yet.** The commands of this page that use the
> latest release do not work today. Build Sandpit from source on Linux: follow
> [Install from source](#install-from-source), then run
> [`sandpit setup`](#set-up-sandpit). The other parts of this page tell what a
> release contains and how you install it.
>
> The [releases page](https://github.com/itbm-labs/sandpit/releases) can have a
> pre-release for tests. The page of a pre-release has the command that
> installs it.

The first release is for Linux hosts. The code also has the vz backend for
macOS and the openvmm backend for Windows (see [macOS](#macos) and
[Windows](#windows)). The optional desktop app has its own packages (see
[Install the desktop app](#install-the-desktop-app)).

## Install with one command

There is no final release yet, so this section applies only after the first
release. Until then, use [Install from source](#install-from-source).

On Linux, one command installs Sandpit and prepares the computer. Run it as
your own user, not with `sudo`:

```console
$ curl -fsSL https://github.com/itbm-labs/sandpit/releases/latest/download/install.sh | sh
```

The script does these steps:

1. It finds your system, and stops with a message when Sandpit has no files
   for it.
2. It downloads the latest release, and checks the signature and the
   SHA-256 of the files. See [Verify a release](#verify-a-release).
3. On Debian, Ubuntu, Fedora and RHEL, it installs the package with `sudo`.
   It shows the command first. On other systems, it installs the tarball
   into `~/.local/lib/sandpit`, with no `sudo`.
4. It offers to start [`sandpit setup`](#set-up-sandpit), which prepares the
   computer, starts the daemon and helps you to choose an agent.

To update Sandpit later, run [`sandpit upgrade`](#update-sandpit), or run the
same command again.

You can read the script before you run it:

```console
$ curl -fsSLO https://github.com/itbm-labs/sandpit/releases/latest/download/install.sh
$ less install.sh
$ sh install.sh
```

The script has these options. Give them after `sh -s --`, for example
`curl -fsSL URL | sh -s -- --dry-run`:

| Option | Use |
| --- | --- |
| `--version VERSION` | Installs this version, for example `0.2.0` or `0.3.0-rc.1`. The default is the latest release that is not a pre-release. The script installs an older version only with this option. |
| `--prefix FOLDER` | Installs the tarball into `FOLDER/lib/sandpit`, and makes links in `FOLDER/bin`. It uses no `sudo` and no package. |
| `--no-setup` | Does not offer to start `sandpit setup`. |
| `--skip-signature` | Goes on when your computer has no program that can check the signature. The script still checks the SHA-256 of the files, and it still stops when the signature is wrong. |
| `--dry-run` | Shows what the script would do, and changes nothing. |
| `--uninstall` | Removes the programs. Your sandboxes, templates, settings and secrets stay. See [Remove Sandpit](#remove-sandpit). |

- With no terminal, for example in a CI job, the script asks nothing and
  does not start setup.
- The script downloads with `curl`, or with GNU Wget. It follows a redirect
  of the server only to an `https` address. The `wget` of BusyBox cannot
  check this, so install `curl` on such a system.
- After an update, the script tells you when the daemon still runs the old
  version, and shows the commands that start the new one.
- The script uses only the daemon of this computer, also when `SANDPIT_HOST`
  or `sandpit host use` selects another one.
- When you run the script as root on a system with no package, it installs
  into `/usr/local`.
- To check the signature, the script needs `ssh-keygen` of OpenSSH 8.1 or
  later, or `cosign`.
- For a mirror of the releases, set `SANDPIT_INSTALL_URL`. The address must
  use `https`, and the mirror must have the paths of the GitHub releases:
  `latest/download/<file>` and `download/v<version>/<file>`.

## Requirements

| Item | Requirement |
| --- | --- |
| Operating system | Linux on x86-64 (amd64) or Arm64 (aarch64). |
| Landlock | Recommended: Linux 5.13 or later with `landlock` in the list of security modules. Without it, `sandpit doctor` shows `helper-jail` as a limited feature. |
| Virtualisation | Not necessary for the gVisor backend. It uses the systrap platform, which needs no KVM. The libkrun backend needs `/dev/kvm`, and your user must be able to open it for reading and writing. See [Prepare the host for the libkrun backend](#prepare-the-host-for-the-libkrun-backend). |
| gVisor | `runsc`. The packages and the tarball contain it. |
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
| Arch Linux, openSUSE and others | A version with glibc 2.34 or later | Tarball |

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
| Git | Optional: the command line tools of macOS, for [clone mode](workspaces.md#clone-mode). To install them, run `xcode-select --install`. |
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
  it at each login, run `sandpit daemon install`, or use the desktop app. See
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

5. Install the daemon as a launchd agent of your user, and start it:

   ```console
   $ out/sandpit daemon install
   ```

   The daemon then also starts at each login. To start it only now, use
   `out/sandpit daemon start`.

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

To start the daemon also when you sign in to Windows, use this command:

```console
> sandpit daemon install
```

It writes the start-up entry `Sandpit Daemon` in the `Run` key of your user
(`HKCU\Software\Microsoft\Windows\CurrentVersion\Run`). The installer does
not write this entry. In the settings of the desktop app, "Install the
service" does the same. `sandpit daemon uninstall` removes the entry.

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
  See [The proxy of the operating system](configuration.md#the-proxy-of-the-operating-system).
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

There is no final release yet, so these steps work only after the first release.
Until then, use [Install from source](#install-from-source).

The [installer script](#install-with-one-command) does these steps for you.
To do them yourself, there are two ways:

- From the [package repository](#install-from-the-package-repository). `apt` or
  `dnf` then also installs each new version.
- From a file, as in the steps below. `sandpit upgrade` then gets each new
  version. Verify the signed `checksums.txt` before you install the file.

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

6. Prepare the computer and start the daemon:

   ```console
   $ sandpit setup
   ```

   See [Set up Sandpit](#set-up-sandpit).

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
pages. The Tab key completes the commands, the flags and the names that the
daemon knows, for example sandboxes, secrets, tokens, MCP servers and policy
rules. There is one man page for each command, for example `man sandpit-run`,
and the page `man sandpitd` for the daemon.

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

Then prepare the computer and start the daemon with `sandpit setup`. See
[Set up Sandpit](#set-up-sandpit).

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

Then prepare the computer and start the daemon with `sandpit setup`. See
[Set up Sandpit](#set-up-sandpit).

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

There is no final release yet. Until then, use
[Install from source](#install-from-source).

The [installer script](#install-with-one-command) with the option
`--prefix ~/.local` does the steps of this section for you.

The tarball has the complete release in one folder. The files need no
administrator, but the first setup can: see
[Commands that need sudo](#commands-that-need-sudo).

| Path in the tarball | Contents |
| --- | --- |
| `sandpit`, `sandpitd` | The CLI and the daemon. |
| `sandpit-vmm`, `sandpit-init` | The helper process of each sandbox, and the guest agent. |
| `sandpit-credential-<name>` | The five [built-in credential helpers](credentials.md#built-in-helpers). |
| `git-remote-sandpit` | A link to `sandpit`: the Git remote helper of clone mode. |
| `lib/sandpit/runsc` and `lib/sandpit/gvisor-bin/` | gVisor `runsc` and its helper binaries. |
| `lib/sandpit/libkrun.so.1`, `lib/sandpit/libkrunfw.so.5` and `lib/sandpit/guest/<arch>/mke2fs` | The [files of the libkrun backend](#the-files-of-the-libkrun-backend). |
| `packaging/` | The systemd user unit and the AppArmor profiles. |
| `share/` | The shell completion and the man pages. |
| `LICENSE`, `NOTICE` and `licenses/` | The licences. |
| `README.md` and `docs/` | This documentation. |

The daemon finds the other files from the place of its own binary. So keep
all files of the tarball together, and put only links into your `PATH`.

1. Download `sandpit_0.1.0_linux_amd64.tar.gz` (or `_arm64`) and verify it.
   See [Verify a release](#verify-a-release).
2. Extract the tarball into `~/.local/lib/sandpit`:

   ```console
   $ mkdir -p ~/.local/lib ~/.local/bin
   $ tar -xzf sandpit_0.1.0_linux_amd64.tar.gz -C ~/.local/lib
   $ mv ~/.local/lib/sandpit_0.1.0_linux_amd64 ~/.local/lib/sandpit
   ```

3. Make the links to the commands:

   ```console
   $ ln -sf ../lib/sandpit/sandpit ~/.local/bin/sandpit
   $ ln -sf ../lib/sandpit/sandpit ~/.local/bin/git-remote-sandpit
   ```

   If `~/.local/bin` is not in your `PATH`, add it in the start file of your
   shell.

4. Prepare the computer and start the daemon with `sandpit setup`. See
   [Set up Sandpit](#set-up-sandpit).

5. Optional: install the man pages. Do this step again after an update:

   ```console
   $ mkdir -p ~/.local/share/man
   $ cp -r ~/.local/lib/sandpit/share/man/. ~/.local/share/man/
   ```

Keep the folder `~/.local/lib/sandpit` for each new version. The AppArmor
profiles and the service of the daemon have the paths of the programs in it.

## Install from source

To try Sandpit, use [Your first run](guides/first-run.md). It needs no
`sudo make install`, and it has a small example. The steps here install Sandpit
for all users of the computer.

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

6. Install `runsc`. The installed daemon does not know your source folder,
   so `sandpit setup` cannot do this step for you. See
   [Install gVisor runsc](#install-gvisor-runsc).
7. Prepare the computer and start the daemon with `sandpit setup`. See
   [Set up Sandpit](#set-up-sandpit).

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
  of `sandpit host add`, and they do not support an `https://` or an
  `http://` host. See
  [Connect to a daemon](sdks.md#connect-to-a-daemon).

### Change the default base template

The [base templates](templates.md#base-templates) of the agents are in
`ghcr.io/itbm-labs/sandpit/base`. A packager or a mirror can change this at
build time. Add this flag to the `-ldflags` of the Go build of `sandpit` and
of `sandpitd`, with the same value for both:

```text
-X github.com/itbm-labs/sandpit/templates.defaultBaseImage=registry.example.com/mirror/sandpit-base:1
```

- The value is the reference of the `full` base template. The other two have
  the same reference with `-slim` and `-docker` at the end, for example
  `registry.example.com/mirror/sandpit-base:1-docker`. When the registry does
  not have one of them, the daemon uses the full one.
- A value with a digest names one image. Sandpit then uses it for `slim`,
  `docker` and `full`.
- Each image must have the parts that
  [Use another base template](templates.md#use-another-base-template) tells.
- A binary with a value that is not valid stops at start with an error.
- The setting `templates.base_image` changes the base template at run time
  (see [Configuration](configuration.md)).

The releases of the project also pin the digests of the base templates. To do
the same in your build, give `make` the digests of the images that the
registry has now:

```console
$ make build BASE_DIGESTS="$(make -s base-digests)"
```

This sets the flag
`-X github.com/itbm-labs/sandpit/templates.defaultBaseDigests=...`. A build with
no pins uses the images that the tags name.

## Set up Sandpit

After you install the files, run `sandpit setup` as your own user. It
prepares the computer step by step, and it ends with the command that starts
your first agent:

```console
$ sandpit setup
```

Setup looks at each step first. It does only what is missing, so you can run
it again at any time.

| Step | What setup does |
| --- | --- |
| `host` | Looks for problems that stop the sandboxes: [`runsc`](#install-gvisor-runsc), `newuidmap` and `newgidmap`, the [subordinate IDs](#add-subordinate-ids), [AppArmor](#apparmor-on-ubuntu) and [`/dev/kvm`](#prepare-the-host-for-the-libkrun-backend). On macOS, it checks the version of macOS and the entitlement of `sandpit-vmm`. For each problem, it shows the command that corrects it, and offers to run it. |
| `service` | Installs the daemon as a [service of your user](#start-the-daemon), starts it, and checks that it can run a sandbox. |
| `proxy` | When your shell uses a [proxy](#a-company-proxy), offers to write it to the settings of the daemon. |
| `linger` | On a Linux server, offers to keep the daemon and the sandboxes after you log out. |
| `preset` | Asks which hosts the sandboxes can open. See [Presets](network-policy.md#presets). |
| `credentials` | Finds the API keys of this computer, and offers to import each one. It shows the names of the keys, never their values. See [Import the keys of this computer](credentials.md#import-the-keys-of-this-computer). |
| `agent` | Asks which agent you want to use. When the agent has no credential, you can log in with your account or type a key. |
| `template` | Offers to prepare the template of the agent. The daemon downloads its files on the host, so the network policy of the sandboxes does not matter. If you say no, the first run of the agent does it. See [The first run of an agent](#the-first-run-of-an-agent). |
| `completion` | Offers to complete the `sandpit` commands with the Tab key in Bash, Zsh or fish. Bash also needs the package `bash-completion`. When it is not installed, setup shows the command that installs it. |
| `updates` | Asks if you want a hint when there is a new version. The default is no. See [Look for a new version each day](#look-for-a-new-version-each-day). |
| `test` | Starts a small sandbox, runs a command in it, and removes it. |

- To take the default answer of a question, press Enter.
- To stop, press Ctrl-C. The finished steps stay. To go on, run
  `sandpit setup` again.
- To skip steps, use `--skip`, for example `--skip completion,test`.
- Setup stops first when `settings.yaml` has an error, because the daemon
  does not start with it. Correct the file with `sandpit settings edit`.
- When your shell does not find `sandpit` in `PATH`, setup writes its next
  commands with the full path of the program.
- Each result is one line that starts with `ok`, `skip`, `todo` or `fail`.
  `todo` is a step that waits for you. The end of setup shows what to do for
  it.
- Setup prints plain lines only, with no colours and no lines that change.
  So it also works with a screen reader and in a simple terminal.

### Commands that need sudo

Most problems of the host need an administrator. Setup shows the full
command, and runs it only after you type `y`:

```text
Your user has no range of 65536 subordinate IDs in /etc/subuid and /etc/subgid. gVisor gives them to the users in a sandbox.
This command corrects it:
  sudo usermod --add-subuids 100000-165535 --add-subgids 100000-165535 user
Run it now? It can ask for your password. [y/N]
```

- Do not run setup itself with `sudo`. The daemon, the secrets and the
  settings are for your own user.
- For the AppArmor profile, setup writes the file
  `~/.local/state/sandpit/setup/sandpit.apparmor` with the paths of your
  programs. You can read the file before you type `y`. The commands copy it
  to `/etc/apparmor.d` and load it.
- After setup adds your user to the `kvm` group, log out and log in again.

### Set up Sandpit in a script

| Flag | Use |
| --- | --- |
| `--yes` | Take the default answer of each question. Setup selects the agent that fits the computer, and can download its template. It does not run a command with `sudo`. |
| `--no-input` | Ask nothing, and change only what a flag selects. Setup installs and starts the service, and keeps the preset. Setup also works like this when it has no terminal. |
| `--agent NAME` | Prepare this agent. `--agent none` prepares no agent. |
| `--preset PRESET` | Set the preset: `allow-all`, `balanced` or `deny-all`. |
| `--import` | Import each API key that setup finds, also the token of the GitHub CLI. |
| `--linger` | Keep the daemon and the sandboxes after you log out. |
| `--completion` | Turn on the completion. |
| `--check-updates` | Turn on the hint about new versions. |
| `--fix` | Also run the commands that correct the host, and do not ask. `sudo` must then need no password. |

For example, this command prepares a build server:

```console
$ sandpit setup --no-input --fix --linger --import --agent claude --preset balanced
```

With `--format json`, setup writes one JSON object to the standard output:
the field `ready`, each step with its `status` and its `hint`, and the next
commands.

| Exit code | Meaning |
| --- | --- |
| 0 | Each step is good, is skipped, or waits for you (`todo`). |
| 1 | A step failed, or this computer cannot run a sandbox. |
| 125 | A flag is wrong, or setup cannot start. |
| 130 | You pressed Ctrl-C. |

The next sections tell you how to do each step yourself.

### A company proxy

The daemon runs as a service, and a service does not get the variables of
your shell. So setup looks for the proxy in `HTTPS_PROXY` and `HTTP_PROXY`,
and for the certificates of the proxy in `SSL_CERT_FILE`. When the daemon
does not know them, setup offers to write them to the settings
[`network.upstream_proxy` and `network.upstream_ca_file`](configuration.md#keys).

- With `--yes`, setup writes them and does not ask. With `--no-input`, it
  shows the command only.
- The settings have no list of hosts that need no proxy. For such a list,
  give the daemon the variables themselves. See
  [Settings in the daemon environment](configuration.md#settings-in-the-daemon-environment).
- `sandpit doctor` also shows a warning when your shell uses a proxy that
  the daemon does not know.

## Install gVisor runsc

The packages and the tarball contain `runsc`. For a source install, install
it yourself.

The daemon looks for `runsc` in this sequence:

1. The path in `runsc.path` of [settings.yaml](configuration.md). If this
   key is set, the daemon looks nowhere else.
2. `runsc` in the `PATH` of the daemon.
3. The folder of `sandpitd`.
4. `lib/sandpit` in the folder of `sandpitd`, as in the tarball.
5. `../lib/sandpit` from the folder of `sandpitd`, for example
   `~/.local/lib/sandpit` for `~/.local/bin/sandpitd`.
6. `/usr/lib/sandpit/runsc`, as in the packages.
7. `/usr/local/bin/runsc`.

The `gvisor-bin` folder of the gVisor release must be next to `runsc`. The
daemon skips a `runsc` with no `gvisor-bin` folder, for example an older
gVisor package of the distribution in `/usr/bin`, and takes the next one.
`sandpit doctor` shows the `runsc` that the daemon uses.

The script `scripts/fetch-runsc.sh` downloads the gVisor release that
Sandpit is tested with. It checks the SHA-512 of the download.
`sandpit doctor` names this release and the commands. When you run
`bin/sandpit setup` in the source folder, setup offers to run them. It puts
`runsc` into `bin/lib/sandpit`.

To install `runsc` for all users of the computer:

1. Download the release for your host:

   ```console
   $ scripts/fetch-runsc.sh -a host bin/gvisor
   ```

2. Install `runsc` and its helper folder side by side:

   ```console
   $ sudo install -d /usr/lib/sandpit
   $ sudo cp -r bin/gvisor/amd64/runsc bin/gvisor/amd64/gvisor-bin /usr/lib/sandpit/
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

`sandpit setup` does these steps for you.

## AppArmor on Ubuntu

Ubuntu 23.10 and later restrict unprivileged user namespaces with the
sysctl `kernel.apparmor_restrict_unprivileged_userns`. The gVisor backend
needs user namespaces. The libkrun backend of a daemon that does not run as
root also needs them: the daemon starts the helper of each microVM in new
user and network namespaces. An AppArmor profile permits them for
`sandpitd`, `sandpit-vmm` and `runsc`. The profile does not confine these
programs.

The `.deb` package installs and loads the profile when the host has
AppArmor 4.0 or later. For a tarball or a source install, `sandpit setup`
offers to install the profile with the paths of your programs. To install the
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
`sandpit setup` offers to add your user to the `kvm` group (step 2).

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

1. Install the service and start the daemon:

   ```console
   $ sandpit daemon install
   ```

   The command enables the unit of the package. After a tarball install, it
   writes the unit `~/.config/systemd/user/sandpitd.service`. When the
   daemon runs in the background already, the service takes its place.

2. Check the state of the daemon:

   ```console
   $ sandpit daemon status
   ```

3. To keep sandboxes running after you log out, turn on lingering:

   ```console
   $ sandpit daemon install --linger
   ```

   When the system asks for more rights, use
   `sudo loginctl enable-linger "$(id -un)"`.

Without lingering, systemd stops your user services, and the sandboxes,
when your last session ends.

`sandpit daemon uninstall` turns the service off, and removes a unit that
Sandpit wrote. You can also use systemd, for example
`systemctl --user enable --now sandpitd` and
`systemctl --user status sandpitd`.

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

The last line must start with `Ready`, and it tells what new sandboxes are.
See [The result of sandpit doctor](troubleshooting.md#the-result-of-sandpit-doctor).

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
- the settings file, and the settings that wait for a restart,
- the free disk space for the data folder. Below 10 GiB it gives a
  warning, and a full disk is a failure. See
  [The disk of the host is full](troubleshooting.md#the-disk-of-the-host-is-full),
- the daemon, its backends and their resource limits,
- the organisation policy,
- the secret store (the keychain, or the file fallback),
- the SSH agent of the host: the socket that the daemon forwards to
  sandboxes, where the daemon found it, and the public keys of the agent.
  See [SSH agent forwarding](credentials.md#ssh-agent-forwarding),
- the registry mirror: on or off, its address, and the size of its cache.
  A mirror that is on in the settings but does not work gives a warning.
  See [Registry mirror](templates.md#registry-mirror).

For each problem, it shows a hint. `sandpit setup` offers to correct the
problems that stop the sandboxes. For the lines on Windows, see
[Check the host on Windows](#check-the-host-on-windows).

## The first run of an agent

The [base templates](templates.md#base-templates) are published and signed.
The agent templates are not published. At the first `sandpit run AGENT`, the
daemon makes the template of the agent on your computer, from the base
template `docker` and the packages of the vendor. This happens once for each
Sandpit version.

- The first agent downloads the base template: 256 MB for `linux/amd64`. It
  uses 1.3 GB on the disk. Claude Code adds a download of 186 MB, and 0.6 GB
  on the disk.
- The next agents download only their own packages.
- For a smaller download, see [Base templates](templates.md#base-templates).
- The host must be able to connect to the registry of the base template
  and to the hosts of the packages, for example `registry.npmjs.org`. See
  [Hosts of the agent packages](templates.md#hosts-of-the-agent-packages).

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

The [installer script](#install-with-one-command) verifies the files that it
downloads. For files that you download yourself, use this section.

Each release has `checksums.txt`, the SHA-256 of each file, and two
signatures of it. The release workflow of the repository makes the
signatures. Verify one of them:

- `checksums.txt.sig` is an OpenSSH signature. You need `ssh-keygen` of
  OpenSSH 8.1 or later, which most computers have. A release has this file
  only when
  [allowed_signers](../packaging/release/allowed_signers) has a public key.
- `checksums.txt.sigstore.json` is a keyless cosign signature. You need
  [cosign](https://docs.sigstore.dev/cosign/system_config/installation/).

1. Verify the OpenSSH signature of `checksums.txt`:

   ```console
   $ curl -fsSLO https://raw.githubusercontent.com/itbm-labs/sandpit/main/packaging/release/allowed_signers
   $ ssh-keygen -Y verify -f allowed_signers -I sandpit-release -n sandpit-release \
       -s checksums.txt.sig < checksums.txt
   ```

   Or verify the cosign signature:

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

Run this command as your own user:

```console
$ sandpit upgrade
```

`sandpit upgrade` asks GitHub for the latest release. When the release is
newer, the next step depends on the way that you installed Sandpit:

| Install | What `sandpit upgrade` does |
| --- | --- |
| The installer script into `~/.local` or another folder, or [the tarball](#install-from-the-tarball) in a folder of its own | It downloads the new version, checks its signature and its SHA-256, and replaces the folder of the programs in one step. |
| A .deb or .rpm package | It downloads the new package, checks its signature and its SHA-256, and shows the command that installs it. In a terminal, it also offers to run the command. |
| Homebrew, winget, Nix, an AUR package or the desktop app | It shows the command or the steps. |
| [From source](#install-from-source) | It shows the latest version. Get the new source, and build it again. |

- To look for a new version and change nothing, use
  `sandpit upgrade --check`. In a script, add `--format json`.
- The sandboxes keep running during the update. A running sandbox keeps the
  old files. A sandbox that you start after the update uses the new helper,
  guest agent and libkrun files.
- The daemon uses the old version until it starts again. Upgrade asks before
  it starts the daemon again. To start it with no question, use `--restart`.
  Until then, the CLI shows a warning. To start the new version yourself, run
  `sandpit daemon restart`.
- When the new daemon starts, the terminals that are open in the sandboxes
  connect again. The agents keep running.
- When the new daemon does not start, upgrade puts the old version of a
  tarball back, and starts the old daemon.
- Upgrade never installs a release with no good signature. To check the
  signature, it uses the public key that is in the release builds of
  Sandpit, or [cosign](https://docs.sigstore.dev/cosign/system_config/installation/).
- Upgrade installs only final releases. To go from one pre-release to the
  next one, run the command on the page of the new pre-release. See the
  [releases page](https://github.com/itbm-labs/sandpit/releases).
- For a mirror of the releases, set `SANDPIT_INSTALL_URL`, as for the
  [installer script](#install-with-one-command).

With the [package repository](#install-from-the-package-repository),
`apt upgrade` and `dnf upgrade` also install new versions. For the AUR
package, update it as you installed it. For a Nix profile, run
`nix profile upgrade sandpit`. These ways do not start the daemon again. The
package names the users whose daemon is still the old one. Each of them runs
`sandpit daemon restart`.

You can also run the installer script again. It does the same update, and it
can install a version that you select. On Windows, see
[Update Sandpit on Windows](#update-sandpit-on-windows). For Homebrew, see
[Install with Homebrew](#install-with-homebrew).

Only the latest release gets security fixes.

An update can change the default runtime folder. On macOS, the folder moved
from `$TMPDIR/sandpit-<uid>` to `~/.sandpit/run`, because macOS removes old
files from the temporary folder. After such an update:

- The new CLI cannot use the daemon of the earlier version. Each command
  gives an error until you restart the daemon with `sandpit daemon restart`.
- The sandboxes keep running. The new daemon finds them in the earlier
  folder. A sandbox uses the new folder after its next start.

A new Sandpit version can change the official agent templates. The first
`sandpit run` or `sandpit create` of each agent after the update then makes
the new template once. Existing sandboxes keep their template. See
[Names of the official templates](templates.md#names-of-the-official-templates).

### Go back to the old version

After an update of a tarball install, the old version stays next to the new
one, for example in `~/.local/lib/sandpit.old`. To go back to it:

```console
$ sandpit upgrade --rollback
```

To undo this, run the same command again. An update keeps only one old
version. The old version cannot always read the data of the newer one. See
[The daemon refuses the data folder of a newer version](troubleshooting.md#the-daemon-refuses-the-data-folder-of-a-newer-version).

For a package, or for another version, use the installer script:

```console
$ curl -fsSL https://github.com/itbm-labs/sandpit/releases/latest/download/install.sh | sh -s -- --version VERSION
```

### Look for a new version each day

Sandpit does not look for new versions by itself. To get a hint when there
is one:

```console
$ sandpit settings set updates.check true
```

The CLI then asks GitHub for the latest release at most one time each day, in
the background. When there is a new version, a later command shows the hint
at most one time each day:

```text
Sandpit 0.2.0 is available. This is Sandpit 0.1.0. To update, run: sandpit upgrade
```

- The request has no data about you, your computer or your version. GitHub
  sees the network address of the request, as for each download.
- The hint shows only in a terminal. It never shows in a CI job, or with
  `--quiet`, `--no-input` or `--format json`.
- Only the CLI looks for a new version. The daemon never does. The desktop app
  has [its own setting](desktop.md#updates).

## Remove Sandpit

On Windows, see [Remove Sandpit on Windows](#remove-sandpit-on-windows).

1. Quit the desktop app, because it uses the daemon.

2. Remove your sandboxes, templates, secrets, settings and logs, and the
   user service of the daemon. The command shows what goes, and asks one
   question:

   ```console
   $ sandpit uninstall
   ```

3. Remove the programs. When you installed Sandpit with the installer
   script, use the script. Give the same `--prefix` as for the install:

   ```console
   $ curl -fsSL https://github.com/itbm-labs/sandpit/releases/latest/download/install.sh | sh -s -- --uninstall
   ```

   The script asks before it stops sandboxes that run. Then it stops the
   daemon, and removes its service, the programs and the files that
   `sandpit setup` made for the Tab key. If the daemon does not stop, the
   script removes nothing. If the daemon of another install runs, the script
   does not stop that daemon.

   Or remove the package yourself. The package manager also removes the
   package of the desktop app, because it needs the `sandpit` package:

   ```console
   $ sudo apt remove sandpit
   ```

   On Fedora or RHEL, use `sudo dnf remove sandpit`. For the AUR package, use
   `sudo pacman -R sandpit-bin`. For a Nix profile, use
   `nix profile remove sandpit`. For a tarball install or a source install, see
   [Remove the files of a tarball or a source install](#remove-the-files-of-a-tarball-or-a-source-install).

To remove only the programs and keep your data, run
`sandpit daemon uninstall` and `sandpit daemon stop`, and do step 3.

The package stops the daemons of all users when you remove it. It names the
users that have running sandboxes. It does not stop these sandboxes, and it
keeps the data of all users.

### What the command removes

`sandpit uninstall` removes:

- the sandboxes and their disks, also the changes of review mode that you did
  not apply, and the work of clone mode that is not on the host
- the templates, the kits and their volumes, and the cache of the registry
  mirror
- the secrets of the daemon and the credentials of the saved hosts, also the
  ones in the keychain
- the settings, your [agent files](agents.md#your-own-agents), the network
  policy, your hooks, the API tokens and the logs
- the [conversation history](history.md) and the token counts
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

For a tarball install, remove the folder and the links:

1. Remove the links and the folder of the release. `sandpit.old` is the
   version before the last update:

   ```console
   $ rm -f ~/.local/bin/sandpit ~/.local/bin/git-remote-sandpit
   $ rm -rf ~/.local/lib/sandpit ~/.local/lib/sandpit.old
   ```

2. If you wrote the systemd user unit yourself, remove it. `sandpit daemon
   uninstall` removes only a unit that Sandpit wrote:

   ```console
   $ rm -f ~/.config/systemd/user/sandpitd.service
   $ systemctl --user daemon-reload
   ```

3. Remove the man pages, if you installed them:

   ```console
   $ rm -f ~/.local/share/man/man1/sandpit.1.gz ~/.local/share/man/man1/sandpit-*.1.gz \
       ~/.local/share/man/man8/sandpitd.8.gz
   ```

4. If you put files into `/usr/lib/sandpit` yourself, for example `runsc`
   and `gvisor-bin`, remove them. Do this step only when no package of
   Sandpit is installed, because the package owns this folder:

   ```console
   $ sudo rm -rf /usr/lib/sandpit
   ```

5. If you installed the AppArmor profile yourself, remove it:

   ```console
   $ sudo apparmor_parser -R /etc/apparmor.d/sandpit
   $ sudo rm -f /etc/apparmor.d/sandpit
   ```
