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

A builder VM, which makes the base disk of a template for the microVM
backends, stops with the daemon. The next start of a sandbox of the
template makes the base disk again.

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
4. On the gVisor backend, if the disk of the sandbox is above its limit,
   the sandbox cannot start. `sandpit inspect` shows the error, and the
   daemon also stops a running sandbox when its disk goes above the limit.
   Remove the sandbox with `sandpit rm`, and make a new sandbox with a
   larger `--disk`. To keep a sandbox below its limit, remove files in it
   while it runs. `sandpit df` shows the disk use.
5. On the microVM backends, the first start of a template can build its
   base disk. The progress shows "building the base disk". See
   [The libkrun backend does not work](#the-libkrun-backend-does-not-work).

The daemon waits 60 seconds for the helper and the guest agent. A slow host
or a large first pull can need more time. Start the sandbox again.

## The libkrun backend does not work

With the backend `auto`, the daemon uses gVisor when the libkrun backend
does not work. `sandpit inspect NAME` shows the backend of a sandbox.

1. Run `sandpit doctor`, and read the lines `/dev/kvm` and
   `backend libkrun`. The line `backend libkrun` gives the reason.
2. If the host has no `/dev/kvm`, turn on hardware virtualisation in the
   firmware. In a virtual machine, turn on nested virtualisation.
3. If your user cannot open `/dev/kvm`, add your user to the `kvm` group.
   Then log out and log in again:

   ```console
   $ sudo usermod -aG kvm "$(id -un)"
   ```

4. If a file of the libkrun backend is missing, install it. See
   [The files of the libkrun backend](install.md#the-files-of-the-libkrun-backend).
5. On Ubuntu 23.10 and later, install the AppArmor profile. See
   [User namespaces are blocked](#user-namespaces-are-blocked).
6. Restart the daemon:

   ```console
   $ systemctl --user restart sandpitd
   ```

The daemon keeps the result of the check of a backend for 15 seconds when
the backend does not work, and for 10 minutes when it works.

A sandbox keeps the backend of its create. A sandbox that the daemon made
on gVisor stays on gVisor. To use libkrun for the same workspace and agent,
remove the sandbox with `sandpit rm NAME`, then make a new one. The remove
also removes the disk of the sandbox.

### The disk of a microVM is full

Programs in the sandbox get the error "No space left on device", and the
sandbox continues to run. The disk of a microVM sandbox has the size of the
disk limit of its create.

1. Remove files in the sandbox, for example Docker images:

   ```console
   $ sandpit exec NAME -- docker system prune
   ```

2. To get a larger disk, remove the sandbox with `sandpit rm NAME`, and
   make a new sandbox with a larger `--disk`.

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

## The first run of an agent builds its template

The first `sandpit run AGENT` or `sandpit create AGENT` builds the official
template of the agent on your computer. The command shows "Building the
NAME template. This happens once for each Sandpit version and can take some
minutes." This is correct. Sandpit does not publish the agent templates.
See [Agent templates on first use](templates.md#agent-templates-on-first-use).

- The build takes some minutes. The first build also downloads the base
  template `ghcr.io/sandpit/base:1`: 1.47 GB for x86-64.
- The builder sandbox needs about 9 GB of free disk until the build ends.
- When a second command needs the same template, it waits for the first
  build.

If the build fails because the network policy does not allow a host, the
error names the hosts, for example "the network policy does not allow
registry.npmjs.org:443, which the build of the codex template needs". The
CLI does not change the policy.

1. Allow the hosts that the error names, for example:

   ```console
   $ sandpit policy allow network registry.npmjs.org:443
   ```

2. Run the command again.

The `kiro` template needs `prod.download.cli.kiro.dev:443`, which the
`balanced` preset does not allow. See
[Network hosts of the build](templates.md#network-hosts-of-the-build).

To build a template again, for example after an update of the base
template:

1. Pull the new base template:

   ```console
   $ sandpit template pull ghcr.io/sandpit/base:1
   ```

2. Build the agent template again:

   ```console
   $ sandpit template build --official claude-code
   ```

A client of the API gets `not_found` for an official agent template that
the host does not have. The hint tells you to build it once with the CLI.
The daemon does not build templates.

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
| `ping` does not work | The gateway blocks ICMP. This also applies to containers in the sandbox. | Use a TCP check, for example `curl`. |
| A UDP protocol does not work | The gateway blocks UDP other than DNS. QUIC clients use TCP. | Use a TCP protocol. |
| `localhost` of the host does not work | The sandbox has its own loopback interface. | Use `host.sandpit.internal:PORT` and a rule. See [Host services](network-policy.md#host-services). |
| A private address does not work | The gateway blocks private ranges. A host name rule cannot open them. | Add an IP or CIDR rule. |
| The rule ID is `builtin:published-port` | The destination is the host address of a published port of a sandbox. No rule can open it, because there is no route between sandboxes. | In the sandbox that publishes the port, connect to the guest port on `127.0.0.1`. See [Published ports of other sandboxes](network-policy.md#published-ports-of-other-sandboxes). |

`sandpit policy check` uses the rules only. It does not know the published
ports. It can show `allow` for a destination that the gateway refuses with
`builtin:published-port`.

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
- Containers that the agent starts in the sandbox do not trust the Sandpit
  CA. HTTPS from a container to an intercepted host fails. To use such a
  host from a container, add the Sandpit CA (`/.sandpit/ca.pem` in the
  sandbox) to the trust store of the container image.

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
   the service. For a host that has no built-in service, make a custom
   secret. See [Custom secrets](credentials.md#custom-secrets).
5. For `copilot`, set the `copilot` secret. The `copilot` service never
   uses the `github` secret. See
   [GitHub Copilot CLI](credentials.md#github-copilot-cli).

The key in the sandbox is always a placeholder, for example
`sk-ant-sandpit-...`. This is correct. The gateway writes the real key into
each request to the host of the service.

## A custom secret does not reach the server

The server gets the placeholder, for example `sandpit-cs-...`, and not the
value.

1. Check the definition. `sandpit secret ls` shows the host and the guest
   variables of each custom secret:

   ```console
   $ sandpit secret ls
   ```

2. Make sure that the program sends the request over HTTPS to exactly that
   host. The gateway replaces the placeholder only there. A placeholder in
   a plain HTTP request, or in a request to another host, is misuse, and
   the gateway blocks the request.
3. Make sure that the placeholder is in a header value, in the query or in
   the body. The gateway does not change the URL path, the header names or
   a compressed body.
4. Restart the sandbox after a new custom secret, new variables or a new
   prefix. A sandbox gets the variables and the placeholder at start:

   ```console
   $ sandpit stop NAME
   $ sandpit start NAME
   ```

5. Make sure that the network policy allows the host.
   `sandpit secret set-custom` warns when it does not.

A blocked request gives a `credential-misuse` record in the policy log, with
the name of the custom secret, for example "custom secret stripe". The
record never contains the value.

## Files in the workspace belong to another user

On the gVisor backend, files that root makes in the sandbox belong to a
subordinate ID of your user on the host.

- In the sandbox, change the owner: `sudo chown -R agent: PATH`.
- On the host, change the owner: `sudo chown -R "$(id -un):" PATH`.

Use the `agent` user in the sandbox for work in the workspace. Use `sudo`
only to install packages.

On the libkrun backend with a rootless daemon, the files that root and
`agent` make in the workspace belong to your user on the host. A write by
another guest user, or by a process with another group ID, gives the error
"Operation not permitted". See
[File ownership](workspaces.md#file-ownership).

A daemon that runs as root gives the sandbox no user namespace. The files
that root makes in the sandbox then belong to root on the host, and can be
setuid programs. `sandpit inspect` shows `file-ownership` in `Limited`. Do
not run such a file on the host. Find the setuid and setgid files in the
workspace with `find PATH -perm /6000`. Run the daemon as your user; see
[Start the daemon](install.md#start-the-daemon).

## I cannot remove the Sandpit data folder

On the gVisor backend, files that the guest made as root belong to your
subordinate IDs, so your user cannot remove them. Use `sandpit rm NAME` and
`sandpit template rm REF`. They remove the files with the correct IDs. If a
folder stays, remove it with `sudo rm -rf`.

## Docker in the sandbox fails

Docker in a gVisor sandbox works with extra `runsc` settings, and some
builds and container options fail. `sandpit inspect` shows `docker` in the
list of limited features.

- Look at the `dockerd` errors in the sandbox, in `/var/log` or in the
  output of the Docker command.
- Build images on the host, then pull them into the sandbox from a
  registry.
- Use the libkrun backend when the host has KVM. A microVM runs the full
  Docker Engine. See [Backend](concepts.md#backend).

### Containers on a bridge network cannot connect out

If `sandpit inspect` shows `docker-network` in the list of limited
features, containers on a Docker bridge network cannot connect out of the
sandbox, and Compose service names do not resolve. Containers with
`--network=host` still work. On gVisor, `sandpit-init` needs the
`iptables-legacy` programs of the template for the bridge networks. The
base template has them.

1. Install `iptables-legacy` in the sandbox. The package stays on the
   sandbox disk. On Debian and Ubuntu, install the `iptables` package. Most
   images have no package lists, so get them first:

   ```console
   $ sandpit exec -u root NAME -- apt-get update
   $ sandpit exec -u root NAME -- apt-get install -y iptables
   ```

   On Alpine, install the `iptables-legacy` package:

   ```console
   $ sandpit exec -u root NAME -- apk add iptables-legacy
   ```

2. Restart the sandbox:

   ```console
   $ sandpit stop NAME
   $ sandpit start NAME
   ```

For new sandboxes, add the package to your template.

### Other Docker problems

- `ping` from a container does not work. The gateway blocks ICMP, and the
  source NAT rule of the guest changes only TCP and UDP.
- HTTPS from a container to an intercepted host fails, because the
  container does not trust the Sandpit CA. See
  [TLS errors on intercepted hosts](#tls-errors-on-intercepted-hosts).
- On gVisor, a container start can fail, rarely, with the error
  "bind-mount /proc/PID/ns/net -> /var/run/docker/netns/ID: no such file or
  directory". Start the container again. `docker compose up` starts only
  the services that do not run.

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

The microVM backends apply the CPU and memory limits in the virtual
machine, and need no cgroups.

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
- As root, the gVisor and libkrun backends are not available, and
  `sandpit doctor` shows "the kernel has no Landlock". Run the daemon as
  your user, or turn on Landlock.

To turn on Landlock, add `landlock` to the `lsm=` boot option of the kernel,
for example `lsm=landlock,lockdown,yama,apparmor,bpf`. Keep the other
modules of the current list. Then restart the host.

## SSH agent forwarding does not work

1. Check the SSH agent of the host:

   ```console
   $ sandpit doctor
   ```

   The `ssh agent` check shows the socket that the daemon uses, and a
   `Key:` line for each key. Follow its hint:

   | The check says | What to do |
   | --- | --- |
   | "found no SSH agent socket" | Start an SSH agent, or set `ssh_agent.socket` in `settings.yaml`. |
   | "The SSH agent has no keys" | Add a key to the agent with `ssh-add`. |
   | "This shell uses another SSH agent" | The daemon does not read `SSH_AUTH_SOCK`. Set `ssh_agent.socket` to the socket of the agent of your shell. |
   | "found no usable SSH agent socket" | A socket fails the checks of the daemon: its owner, the owner of its folder, or the user of the agent process. Correct the socket, or use another agent. |

   See [The SSH agent socket of the host](credentials.md#the-ssh-agent-socket-of-the-host).

2. Check the settings of the sandbox. `sandpit inspect NAME` shows the
   `SSH agent:` row. With `off`, the sandbox has no `SSH_AUTH_SOCK`. The
   settings are fixed when you make the sandbox. To change them, remove the
   sandbox and make it again with `--ssh-agent` and `--ssh-key`.
3. In the sandbox, list the keys that the guest sees:

   ```console
   $ sandpit exec NAME -- ssh-add -l
   ```

   If a key is missing, compare its fingerprint and comment with the `Key:`
   lines of `sandpit doctor`. A `--ssh-key` value that matches no key is not
   an error.
4. If `ssh` says "agent refused operation", the signature was denied. With
   the approvals on, answer each signature in time. The default timeout is
   30 seconds. Watch for requests in a second terminal:

   ```console
   $ sandpit approvals --follow
   ```

5. Allow SSH to the server, for example
   `sandpit policy allow network github.com:22 --sandbox NAME`.

If the daemon log says that the guest agent does not support SSH agent
forwarding, restart the sandbox. A sandbox that started before an update of
Sandpit has the old guest agent.

## A file watcher misses changes on the host

The daemon replays host file events in sandboxes in direct mode. See
[File watchers](workspaces.md#file-watchers).

- The replay gives `IN_ATTRIB` and `IN_CLOSE_WRITE` events, not
  `IN_MODIFY`. Some tools ignore these events. Use the polling mode of the
  watcher, for example `CHOKIDAR_USEPOLLING=1`.
- If `sandpit inspect NAME` shows `file-events` in the limited features,
  the sandbox has more folders than the watch limit. See
  [Large workspaces](workspaces.md#large-workspaces).
- If the daemon log says "restart the sandbox to use file events", the
  sandbox has an old guest agent. Restart the sandbox.
- Check that `file_events.enabled` is not `false` in `settings.yaml`. A
  change applies at the next start of a sandbox.
- The replay works only in direct mode.
- On macOS, `sandpitd` must be a cgo build. A `sandpitd` built with
  `CGO_ENABLED=0` gives no replay. See
  [Build the vz backend from source](install.md#build-the-vz-backend-from-source).

## A fetch from a sandbox in clone mode fails

| Error | What to do |
| --- | --- |
| `git: 'remote-sandpit' is not a git command` | Put `git-remote-sandpit` in the `PATH` of your shell. It is a link to `sandpit`. `sandpit doctor` checks it. See [Install](install.md). |
| "sandbox NAME is not running" | Start the sandbox with `sandpit start NAME`, then fetch again. |
| "the clone of sandbox NAME is not ready" | The sandbox makes its clone at the first start. Wait for the start to end. If the clone failed, `sandpit inspect NAME` shows the error. |
| "pushing to a sandbox is not supported" | This is correct. Fetch the commits of the agent with `git fetch sandpit-NAME`. |
| The sandbox does not exist | Remove the old remote with `git remote remove sandpit-NAME`. |

A create in clone mode fails when the host repository has a remote
`sandpit-NAME` with another URL. Give the sandbox another name with
`--name`, or remove the remote. See [Clone mode](workspaces.md#clone-mode).

## A published port does not work

See [Problems and fixes](ports.md#problems-and-fixes) in the page about
published ports.

## A command says "comes in phase N"

The feature is not available in this release. The CLI stops with exit code
125, and the API returns `not_implemented` (HTTP 501). See the roadmap in
the [README](../README.md#status).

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
