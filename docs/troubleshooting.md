# Troubleshooting

This page helps you find and correct common problems with Sandpit. Start
with `sandpit doctor`. It checks the host and gives a hint for each problem
that it finds.

```console
$ sandpit doctor
```

## Find the logs

| Log | Command or path |
| --- | --- |
| Daemon log | `sandpit daemon logs`, or `~/.local/state/sandpit/sandpitd.log` |
| Start errors of the daemon | `journalctl --user -u sandpitd` |
| Helper log of a sandbox | `$XDG_RUNTIME_DIR/sandpit/sb/<id>/vmm.log` |
| Policy log | `sandpit policy log`, or `~/.local/state/sandpit/audit.jsonl` |

`sandpit inspect NAME` shows the ID, the state, the error, the warnings and
the limited features of a sandbox.

For more detail, start the daemon with debug logs:

1. Add a drop-in file:

   ```console
   $ systemctl --user edit sandpitd
   ```

2. Replace the start command:

   ```ini
   [Service]
   ExecStart=
   ExecStart=/usr/bin/sandpitd -log-level debug
   ```

3. Restart the daemon:

   ```console
   $ systemctl --user restart sandpitd
   ```

The logs never contain secret values, header values or request bodies.

## The CLI cannot connect to the daemon

1. Check that the daemon runs:

   ```console
   $ systemctl --user status sandpitd
   ```

2. Start it if it does not run:

   ```console
   $ systemctl --user enable --now sandpitd
   ```

3. Check that `XDG_RUNTIME_DIR` is set in your shell:

   ```console
   $ echo "$XDG_RUNTIME_DIR"
   ```

   Some SSH and `su` sessions do not set it. The CLI and the daemon must use
   the same runtime folder. With no `XDG_RUNTIME_DIR`, Sandpit uses
   `/run/user/<uid>/sandpit` if that folder is yours, else
   `/tmp/sandpit-<uid>`. Set it for your shell:

   ```console
   $ export XDG_RUNTIME_DIR=/run/user/$(id -u)
   ```

4. If you set `SANDPIT_RUNTIME_DIR`, set the same value for the daemon and
   for the CLI.

If Sandpit says that the runtime folder belongs to another user, is a
symbolic link, or can be changed by other users, remove that folder or set
another `XDG_RUNTIME_DIR` or `SANDPIT_RUNTIME_DIR`. Another user can make
`/tmp/sandpit-<uid>` before you. Sandpit does not use such a folder.

If the CLI says that the process on the socket is another user, that
process is not your daemon. The CLI sends it nothing. Remove the folder of
the socket, or set `XDG_RUNTIME_DIR` or `SANDPIT_RUNTIME_DIR` to a folder
that only you can write to.

If the daemon log says that another daemon owns the socket, stop the other
daemon first. Run only one daemon for each user.

If the daemon log says that another sandpitd uses the data (or config, or
state) folder with a socket, a daemon of your user runs with another runtime
folder, for example the systemd service of another session. Use that daemon:
set `SANDPIT_RUNTIME_DIR` to the folder of its socket, as the error says.
Or stop it first. Two daemons on the same sandboxes would damage them.

## The sandboxes stop when I log out

systemd stops your user services when your last session ends. Enable
lingering:

```console
$ loginctl enable-linger "$(id -un)"
```

## A sandbox keeps running after the daemon stops

This is the correct behaviour. Each sandbox has its own helper process, so
a stop, a restart or an update of the daemon does not stop the sandboxes.
The next daemon finds them again. To stop a sandbox, use
`sandpit stop NAME`.

## runsc is not found

The daemon looks for `runsc` in `runsc.path` of `settings.yaml`. If that
key is empty, it looks in its `PATH`, then in `/usr/lib/sandpit/runsc`,
then in `/usr/local/bin/runsc`, and takes the first `runsc` with the
`gvisor-bin` folder next to it. `sandpit doctor` shows the `runsc` that it
finds, or each `runsc` that has no `gvisor-bin` folder.

1. Install `runsc`. See [Install gVisor runsc](install.md#install-gvisor-runsc).
2. Make sure that the `gvisor-bin` folder is next to `runsc`.
3. If `runsc` is in another place, set `runsc.path` in
   `~/.config/sandpit/settings.yaml`.
4. Restart the daemon.

## The user has no subordinate IDs

The gVisor backend needs one range of at least 65536 subordinate IDs for
your user, in `/etc/subuid` and in `/etc/subgid`. Smaller ranges do not add
up, and a range that holds your own user or group ID does not count. The
error message and `sandpit doctor` tell you what is wrong.

1. Add a range:

   ```console
   $ sudo usermod --add-subuids 100000-165535 --add-subgids 100000-165535 "$(id -un)"
   ```

2. Restart the daemon:

   ```console
   $ systemctl --user restart sandpitd
   ```

See [Add subordinate IDs](install.md#add-subordinate-ids).

## newuidmap or newgidmap fails

1. Install the helpers: `sudo apt install uidmap` (Debian and Ubuntu) or
   `sudo dnf install shadow-utils` (Fedora).
2. Make sure that they have the set-user-ID bit or file capabilities:

   ```console
   $ ls -l /usr/bin/newuidmap /usr/bin/newgidmap
   $ getcap /usr/bin/newuidmap /usr/bin/newgidmap
   ```

3. If you changed the systemd unit, make sure that it does not set
   `NoNewPrivileges=yes`. This setting stops `newuidmap` and `newgidmap`.

## User namespaces are blocked

The error is often "operation not permitted" when the sandbox starts.

1. On Ubuntu 23.10 and later, check the AppArmor restriction:

   ```console
   $ sysctl kernel.apparmor_restrict_unprivileged_userns
   ```

   If the value is `1`, install the Sandpit AppArmor profile. See
   [AppArmor on Ubuntu](install.md#apparmor-on-ubuntu).

2. Check that the profile is loaded:

   ```console
   $ sudo aa-status | grep sandpit
   ```

3. If `sandpitd`, `sandpit-vmm` or `runsc` are not in `/usr/bin` and
   `/usr/lib/sandpit`, change the paths in `/etc/apparmor.d/sandpit`, and
   load the profile again with `sudo apparmor_parser -r /etc/apparmor.d/sandpit`.

4. Check the limit of user namespaces. The value must be more than 0:

   ```console
   $ sysctl user.max_user_namespaces
   ```

5. On some older Debian kernels, unprivileged user namespaces are off.
   Check the value; it must be `1`:

   ```console
   $ sysctl kernel.unprivileged_userns_clone
   ```

## The sandbox does not start

1. Show the state and the error:

   ```console
   $ sandpit inspect NAME
   ```

2. Read the helper log in `$XDG_RUNTIME_DIR/sandpit/sb/<id>/vmm.log`.
3. Read the daemon log.
4. If the disk of the sandbox is above its limit, the sandbox cannot start.
   `sandpit inspect` shows the error, and the daemon also stops a running
   sandbox when its disk goes above the limit. Remove the sandbox with
   `sandpit rm`, and make a new sandbox with a larger `--disk`. To keep a
   sandbox below its limit, remove files in it while it runs. `sandpit df`
   shows the disk use.

The daemon waits 60 seconds for the helper and the guest agent. A slow host
or a large first pull can need more time. Start the sandbox again.

## A rootless sandbox has no resource limits

`sandpit doctor` shows `resource_limits: not enforced`, and `sandpit
inspect` shows `resource-limits` in `Limited`. With no root, runsc cannot
apply limits. The daemon uses a systemd user scope for each sandbox. This
needs:

- cgroup v2. Most distributions since 2021 use it. To check, run this
  command. The output must be `cgroup2fs`.

  ```console
  $ stat -fc %T /sys/fs/cgroup
  ```

- The daemon as the systemd user service:

  ```console
  $ systemctl --user enable --now sandpitd
  ```

- The D-Bus user bus, and the systemd user manager on it. On Debian and
  Ubuntu, install the `dbus-user-session` package, then log out and log in
  again.
- The `cpu`, `memory` and `pids` controllers for the user manager. To check,
  run this command:

  ```console
  $ cat /sys/fs/cgroup/user.slice/user-$(id -u).slice/user@$(id -u).service/cgroup.controllers
  ```

  If a controller is missing, add a drop-in file for `user@.service` as
  root:

  ```console
  $ sudo mkdir -p /etc/systemd/system/user@.service.d
  $ printf '[Service]\nDelegate=cpu memory pids\n' | sudo tee /etc/systemd/system/user@.service.d/delegate.conf
  $ sudo systemctl daemon-reload
  ```

  Then log out and log in again.

A sandbox gets its limits when it starts. After you fix the host, restart
the sandboxes. When the daemon cannot put a sandbox in its scope, or cannot
check the limits of the scope, the sandbox starts with no limits. The daemon
log then has a warning, and `sandpit inspect` shows `resource-limits` in
`Limited` until a start applies the limits.

## The template pull fails

1. Check the network of the host. The daemon pulls on the host, not in the
   sandbox.
2. For a private registry, log in with your usual tool, for example
   `docker login registry.example.com`. The daemon uses the Docker
   credential helpers and `~/.docker/config.json` of the host.
3. Behind a company proxy, set `HTTPS_PROXY` and `NO_PROXY` for the
   daemon. See
   [Settings in the daemon environment](configuration.md#settings-in-the-daemon-environment).
   The sandbox traffic also uses this proxy, or the proxy in
   `network.upstream_proxy` of `settings.yaml`.
4. The host must resolve each name that a sandbox sends to the proxy.
   The daemon refuses a name that the host cannot resolve, because it must
   check the addresses of the name first.

## A connection is blocked in the sandbox

1. Find the decision in the policy log:

   ```console
   $ sandpit policy log --sandbox NAME
   ```

2. Check the decision for the URL:

   ```console
   $ sandpit policy check https://api.example.com/ --sandbox NAME
   ```

3. Add a rule if the agent needs the host:

   ```console
   $ sandpit policy allow network api.example.com --sandbox NAME
   ```

Other reasons:

| Problem | Reason | Solution |
| --- | --- | --- |
| `Could not resolve host` | The DNS filter answers `NXDOMAIN` for names that no allow rule can match. | Add an allow rule for the name. |
| IPv6 does not work | The sandbox has no IPv6 route. DNS gives only IPv4 addresses. | Use IPv4. |
| `ping` does not work | The gateway blocks ICMP. | Use a TCP check, for example `curl`. |
| A UDP protocol does not work | The gateway blocks UDP other than DNS. QUIC clients use TCP. | Use a TCP protocol. |
| `localhost` of the host does not work | The sandbox has its own loopback interface. | Use `host.sandpit.internal:PORT` and a rule. See [Host services](network-policy.md#host-services). |
| A private address does not work | The gateway blocks private ranges. A host name rule cannot open them. | Add an IP or CIDR rule. |

## TLS errors on intercepted hosts

The gateway decrypts TLS for hosts with a credential binding or an HTTP
rule. For these hosts, the guest must trust the Sandpit CA. `sandpit-init` adds
the CA to the system bundle, and sets `NODE_EXTRA_CA_CERTS`,
`SSL_CERT_FILE`, `REQUESTS_CA_BUNDLE`, `CURL_CA_BUNDLE` and
`GIT_SSL_CAINFO`.

Some programs use their own trust store or pin their certificates:

- For Java, import `/.sandpit/ca.pem` into the trust store of the JVM in
  the sandbox:

  ```console
  $ sudo keytool -importcert -noprompt -cacerts -alias sandpit -file /.sandpit/ca.pem
  ```

- For a program that pins its certificates, remove the HTTP rule for its
  host. A host with a credential binding is always intercepted.
- A program that replaces `SSL_CERT_FILE` or the other variables does not
  see the Sandpit CA. Do not change these variables in your scripts.

If the upstream server uses a company CA, for example behind a TLS proxy,
set `network.upstream_ca_file` in `settings.yaml`. Then restart the daemon
and restart the sandbox. The gateway and the guests trust the certificates
of this file.

## The agent says that its API key is not valid

1. Check that the secret exists:

   ```console
   $ sandpit secret ls
   ```

2. Set the secret if it is missing, for example with
   `sandpit secret set anthropic`.
3. Restart the sandbox. A sandbox gets the placeholder of a new service
   only at start:

   ```console
   $ sandpit stop NAME
   $ sandpit run claude
   ```

4. Look for `credential-misuse` records in the policy log. The gateway
   blocks a request that sends the placeholder to a host outside its
   service, for example to a custom base URL. Use the default API host of
   the service.

The key in the sandbox is always a placeholder, for example
`sk-ant-sandpit-...`. This is correct. The gateway writes the real key into
each request to the host of the service.

## Files in the workspace belong to another user

Files that root makes in the sandbox belong to a subordinate ID of your
user on the host.

- In the sandbox, change the owner: `sudo chown -R agent: PATH`.
- On the host, change the owner: `sudo chown -R "$(id -un):" PATH`.

Use the `agent` user in the sandbox for work in the workspace. Use `sudo`
only to install packages.

A daemon that runs as root gives the sandbox no user namespace. The files
that root makes in the sandbox then belong to root on the host, and can be
setuid programs. `sandpit inspect` shows `file-ownership` in `Limited`. Do
not run such a file on the host. Find the setuid and setgid files in the
workspace with `find PATH -perm /6000`. Run the daemon as your user; see
[Start the daemon](install.md#start-the-daemon).

## I cannot remove the Sandpit data folder

Files that the guest made as root belong to your subordinate IDs, so your
user cannot remove them. Use `sandpit rm NAME` and `sandpit template rm
REF`. They remove the files with the correct IDs. If a folder stays, remove
it with `sudo rm -rf`.

## Docker in the sandbox fails

Docker in a gVisor sandbox works with extra `runsc` settings, and some
builds and container options fail. `sandpit inspect` shows `docker` in the
list of limited features.

- Look at the `dockerd` errors in the sandbox, in `/var/log` or in the
  output of the Docker command.
- Build images on the host, then pull them into the sandbox from a
  registry.
- The microVM backends of phase 2 run the full Docker Engine.

## A sandbox uses more CPU or memory than its limits

On the gVisor backend, the CPU, memory and process limits of a sandbox need
cgroups:

- As root, `runsc` applies the limits. It must be able to write to the
  cgroup file system. In a container, mount `/sys/fs/cgroup` read-write.
- Rootless, the daemon puts each sandbox in a systemd user scope with the
  limits. See
  [A rootless sandbox has no resource limits](#a-rootless-sandbox-has-no-resource-limits).

When the limits do not apply, a sandbox can use all the CPUs and all the
memory of the host. The disk limit still applies, because the daemon checks
the disk use and stops a sandbox above its limit. Sandpit tells you when the
limits do not apply:

- `sandpit doctor` shows `warn` for the `resource limits` check.
- `sandpit create` and `sandpit run` show a warning, and `sandpit inspect`
  shows `resource-limits` in the list of limited features.

The microVM backends of phase 2 apply the limits in the VM.

## The kernel has no Landlock

The helper of each sandbox restricts itself with Landlock and seccomp.
Landlock needs Linux 5.13 or later, with `landlock` in the list of security
modules. To check, run this command. The output must contain `landlock`.

```console
$ cat /sys/kernel/security/lsm
```

- Rootless, a sandbox starts with seccomp only. The helper then has the
  file access of your user. `sandpit doctor` shows `helper-jail` in the
  list of features that work only partly, and `sandpit inspect` shows it
  in `Limited`.
- As root, the gVisor backend is not available, and `sandpit doctor` shows
  "the kernel has no Landlock". Run the daemon as your user, or turn on
  Landlock.

To turn on Landlock, add `landlock` to the `lsm=` boot option of the kernel,
for example `lsm=landlock,lockdown,yama,apparmor,bpf`. Keep the other
modules of the current list. Then restart the host.

## A command says "comes in phase N"

The feature is not in phase 1. The CLI stops with exit code 125, and the
API returns `not_implemented` (HTTP 501). See the roadmap in the
[README](../README.md#status).

## Exit codes of the CLI

| Code | Meaning |
| --- | --- |
| 0 | Success. |
| 1 | The command failed on the host, for example a local file that is not valid. |
| 125 | A Sandpit error: a wrong command line, an error from the daemon, no connection to the daemon, or a feature of a later phase. |
| 126 | The command in the sandbox cannot run. |
| 127 | The command in the sandbox is not found. |
| Other | The exit code of the agent or the command (`sandpit run` and `sandpit exec`). |

## Slow file access

- If the workspace is on a network or cloud-synced folder, move it to a
  local disk. `sandpit inspect` shows a `network-folder` warning.
- Put large dependency and build folders in shadow folders, for example
  `--shadow node_modules`. See [Shadow folders](workspaces.md#shadow-folders).

## Information for a bug report

Collect this information:

```console
$ sandpit version
$ sandpit doctor
$ sandpit inspect NAME
$ sandpit daemon logs --tail 200
$ journalctl --user -u sandpitd --since "1 hour ago"
```

Remove private data, such as host names and paths, before you share it.
Report security problems privately. See [SECURITY.md](../SECURITY.md).
