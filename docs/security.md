# Security model

This page describes what Sandpit protects, how it protects it, and the
risks that stay. It also tells you what phase 1 does and does not protect
against. To report a vulnerability, read [SECURITY.md](../SECURITY.md).

## Assets and attacker

Sandpit treats the agent, and all code that it runs, as hostile. This
includes the packages that the agent installs, the containers that it
starts, and the content that it reads from the network.

Sandpit protects these assets:

- the files of the host,
- the credentials of the host,
- the host network and the networks that the host can reach,
- the other sandboxes.

Sandpit does not protect the workspace from the agent. The agent can change
workspace files by design. Use Git to review and undo the changes. Clone
mode (phase 2) and review mode (phase 3) give more recovery options.

## Threat model

The table shows the controls of phase 1. Controls of later phases have
their phase.

| Threat | Controls | Residual risk |
| --- | --- | --- |
| Escape from the guest to the host | The gVisor user-space kernel. A jailed helper process for each sandbox, with Landlock, seccomp (also for the system calls of other architectures) and, as root, no capabilities but `CAP_KILL`. User and network namespaces with no root. MicroVMs with a hardware boundary come in phase 2. | A gVisor bug or a host kernel bug. gVisor gives a weaker boundary than a virtual machine. With no Landlock in the kernel, only seccomp restricts a rootless helper (`helper-jail`). A daemon that runs as root gives the guest the user IDs of the host, so root in the sandbox makes root files, setuid programs included, in the workspace and the mounts (`file-ownership`). |
| Read of host files | Only the workspace and the mounts that you give are visible. | The agent can read all workspace files, `.env` files included. |
| Code that runs on the host later | Host-side checks of the Git hooks and config of each Git directory that the sandbox can write, submodules and nested repositories included. Clone mode (phase 2) and review mode (phase 3). | You can still run changed build scripts, for example npm scripts or a `Makefile`. Review them first. A Git directory past the search limits gets an alert, not a check. |
| Theft of credentials | Placeholders in the guest, injection on the host, removal of secrets from responses, and blocks for misuse. | The agent can use a credential with its bound hosts, for example to spend API credit. HTTP path rules reduce this risk. Phase 1 has no rate limit for a binding. |
| Data exfiltration | Deny-by-default egress, DNS filtering, and an audit record for each connection. | Data can leave through an allowed host. HTTP rules, for example a deny for `POST` to a paste API, reduce this risk. |
| Access to the host network | Loopback, private, link-local and metadata ranges are blocked. Host ports need a rule. | Hosts on your intranet that a rule allows. |
| Attack on another sandbox | A separate helper, disk, network namespace and gateway for each sandbox. | None known in the design. |
| Use of the daemon API from a guest | The socket is never in a guest. The gateway has no route to it. The daemon checks the peer credentials of each connection. | Other processes of the same host user can use the API, as with the Docker socket. |
| A malicious template | A signed base template. Sandpit builds the agent templates on your computer from files in the Sandpit binaries, and the daemon never pulls an official agent template name. Kits with an approval for each capability come in phase 4. | Phase 1 does not check template signatures when it pulls. A template that you choose runs with the rights of a sandbox. |
| Abuse of resources | A CPU, memory, process and disk limit for each sandbox. With no root, a systemd user scope applies the CPU, memory and process limits. The daemon checks the disk use and stops a sandbox above its disk limit. | With no root and no systemd user manager with cgroup v2, a sandbox has no CPU, memory or process limits. On the gVisor backend the sandbox disk has no fixed size: a sandbox can write more than its limit between two disk checks (at most 30 seconds apart, less near the limit) before the daemon stops it. A sandbox can load the shared host network link. |
| Manipulation of the user | Approval prompts show the exact scope, default to "once" and warn about wildcards. The daemon limits the number of prompts. | A user can approve a broad rule. |

## Rules for the code

- **Data from a guest is untrusted.** This includes network frames, guest
  agent replies, tar streams for `sandpit cp`, URLs and file paths.
  `sandpit cp` from a sandbox refuses path traversal, links that point
  out of the target folder, more than one top entry, and links that the
  sandbox can make at the destination (see
  [Copy files](workspaces.md#copy-files)).
- **No secret in logs.** The proxy removes auth headers and known secret
  values from all logs and events. Logs record only the names of the
  headers that the proxy changed.
- **The CA key stays in the secret store.** Leaf certificates are valid for
  24 hours and stay only in memory.
- **The daemon runs as the user, not as root.** The gVisor backend uses the
  `newuidmap` and `newgidmap` helpers for user namespaces. A daemon that
  runs as root works, but the sandbox then has no user namespace: the files
  that root makes in the sandbox belong to root on the host and can have
  the setuid bit. The backend shows `file-ownership` as a limited feature
  in this mode.
- **The helper does not trust its runtime folder.** The helper can write
  to its runtime folder, so the daemon never follows a symbolic link there
  and reads only regular files from it.
- **Each parser of guest data has a fuzz test.** This includes the frame
  input, the DNS server, the HTTP and TLS sniffers, the guest agent protocol
  and the tar extraction.
- **Releases are reproducible and signed.** Each release has an SBOM and a
  Sigstore signature. An external security audit comes before version 1.0.
- **No telemetry.** Sandpit sends no telemetry.

## gVisor and virtual machines

Phase 1 uses gVisor on all hosts. gVisor is a user-space kernel. It
receives the system calls of the sandbox and implements them, so the
sandbox does not use the host kernel directly. gVisor itself uses a small
set of host system calls, under seccomp.

A virtual machine gives a stronger boundary. The guest then has its own
kernel behind hardware virtualisation, and an attacker must find a bug in
the hypervisor or the VMM. In gVisor, a bug in gVisor or in the host system
calls that gVisor uses can be enough.

Use phase 1 for agents that you do not fully trust. Do not use it as your
only protection against a skilled attacker who targets you. The microVM
backends come in phase 2.

## What phase 1 protects against

- The agent deletes or changes files outside the workspace and the mounts.
- The agent reads your SSH keys, your cloud credentials or other files in
  your home folder.
- The agent reads the real value of an API key or a token that Sandpit
  injects.
- The agent sends an injected secret, or its placeholder, to another host.
- The agent connects to a host that the policy does not allow, also from a
  container in the sandbox or with no proxy settings.
- The agent uses DNS queries to send data to a domain that the policy does
  not allow (`balanced` and `deny-all`).
- The agent connects to your router, your intranet, a cloud metadata
  service or a port on the host without a rule.
- The agent adds a Git hook in the workspace that runs on the host.
- The agent reaches the Sandpit API or another sandbox.

## What phase 1 does not protect against

- **Data that leaves through an allowed host.** For example, the agent can
  use the `github` secret. It can then push to each repository that your
  token can write to. Use a fine-grained token with access to one
  repository, and HTTP rules. See
  [HTTP method and path rules](network-policy.md#http-method-and-path-rules).
- **Use of a credential with its own host.** The agent can use your API key
  as much as it wants. Set spending limits with your provider.
- **Changes in the workspace.** The agent can change or delete all
  workspace files. It can also add code that runs when you build or test on
  the host. Review the changes before you run them.
- **Dangerous Git configuration.** The daemon sends an alert for dangerous
  Git config keys, but it does not remove them. Read the alert before you
  run Git on the host. See [Protected Git paths](workspaces.md#protected-git-paths).
- **A bug in gVisor or in the host kernel.** See
  [gVisor and virtual machines](#gvisor-and-virtual-machines).
- **CPU, memory and process use with no systemd.** With no root, the
  limits need cgroup v2 and the systemd user manager. With no such host
  support, a sandbox has no CPU, memory or process limits.
- **Other programs of your user.** Each process of your host user can use
  the API socket and read the Sandpit files.
- **Secrets in the file store.** On a host with no Secret Service and no
  `systemd-creds` that works for the daemon, the secret file is not
  encrypted. It has mode 0600. A daemon with no root needs systemd 256 or
  later for `systemd-creds --user`.
- **TLS on intercepted hosts.** For hosts with a credential or an HTTP rule,
  the daemon decrypts the traffic on the host. The daemon can see the
  requests to these hosts. It does not log their headers or bodies.
- **Approvals that you give.** An approval can add a broad rule. Read the
  scope and the warning of each approval.
- **DNS rebinding through an upstream proxy.** With an upstream proxy, the
  daemon resolves each host name on the host first. It refuses the name
  when an address is private and no IP or CIDR rule allows it, or when an
  IP or CIDR deny rule matches an address. Then it sends the name to the
  proxy, and the proxy resolves the name again. A DNS answer that changes
  between the two lookups can send the connection to a private address or
  to a denied range. The rules of your proxy then apply.
- **WebSocket messages on intercepted hosts.** The daemon removes secret
  values from HTTP responses, but not from WebSocket messages after the
  upgrade.

## Recommendations

1. Use `deny-all` and explicit rules for sensitive work.
2. Give each sandbox only the secrets that it needs. Use sandbox secrets in
   place of global secrets where possible.
3. Use tokens with small scopes, for example fine-grained GitHub tokens.
4. Add HTTP rules for code hosts and for APIs that accept uploads.
5. Keep approvals off for unattended runs.
6. Watch `sandpit policy log --follow` when an agent works on sensitive
   code.
7. Review the changes of the agent before you build or run them on the
   host.
8. Verify the signatures of releases and templates.
9. Update Sandpit and the templates regularly. CI builds the base template
   again each week. See
   [Security updates of the base template](templates.md#security-updates-of-the-base-template).
