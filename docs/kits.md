# Kits

This page explains kits: what a kit is, how to make a sandbox from kits,
the permissions of kits (grants and approvals), what occurs at each start
of a kit sandbox, how to make a kit sandbox again (recreate), the
organisation policy, the limits and how to correct problems.

You can use kits with the `sandpit` command, the API or the Go SDK. Each
section gives the command first, then the API. See
[Kit commands](#kit-commands) for a list of the commands.

## What a kit is

A kit is an OCI image with a kit descriptor in the image annotation
`vnd.docker.sandbox.kit.descriptor`. The descriptor follows the Docker
Sandbox Kit Specification v3. `GET /v1/system` gives the version of the
specification in `kit_spec_version`.

There are two kinds of kit:

- A **workload kit** gives the image of the sandbox: its root file system,
  its environment and its command. Each kit sandbox has one workload kit,
  and it is the first kit of the list.
- A **mixin kit** adds to the workload kit, for example files or
  capability requests.

A kit asks for **capabilities**. Each capability request has a type, for
example `network-policy@2` or `credential@1`. The daemon applies only the
types that it supports. `GET /v1/system` gives these types in
`kit_capabilities`.

- A required request of a type that the daemon does not support stops the
  create. The error has the reason `kit_capability_unsupported` and names
  the type.
- An optional request of such a type is skipped. The selection record of
  the sandbox shows it (see [Kit state](#kit-state)).
- You can turn off an optional request with `reject_capabilities`.

A kit can declare **arguments**, for example a token. You give the values
with the reference of the kit. The values are private: no log, event,
error or API answer shows them.

## Make a sandbox from kits

Give each kit with `--kit` to `sandpit create` or `sandpit run`. Give the
workload kit first:

```sh
sandpit create shell --name my-kit-box \
  --kit ghcr.io/acme/agent-kit:1,region=eu \
  --kit ghcr.io/acme/tools-kit:2 \
  --reject-capability clipboard@1
```

The value of `--kit` is `REF[,NAME=VALUE...]`: the kit reference, then
the arguments of the kit. A comma that comes before `NAME=` starts a new
argument. Another comma is part of the value before it, so
`--kit ghcr.io/acme/kit:1,hosts=a,b` gives the value `a,b` to `hosts`.
Other processes on the host can read the command line. Do not give a
secret as an argument value on the command line.

`sandpit run AGENT --kit REF` makes the sandbox and attaches to it. With no
AGENT, `sandpit run --kit REF` uses the sandbox of the folder that has
these kits. `--template` does not work with `--kit`, and
`--reject-capability` and the `--kit-*` flags need `--kit`. A relative
path in an `oci-layout:` reference starts at the current folder.

With the API, give the kits in the `kits` field of `POST /v1/sandboxes`,
the workload kit first:

```json
{
  "agent": "shell",
  "name": "my-kit-box",
  "workspace": "/home/me/src/my-app",
  "kits": [
    {"ref": "ghcr.io/acme/agent-kit:1", "args": {"token": "..."}},
    {"ref": "ghcr.io/acme/tools-kit:2"}
  ],
  "reject_capabilities": ["clipboard@1"],
  "start": true
}
```

With the Go SDK:

```go
op, err := c.CreateSandbox(ctx, api.SandboxCreate{
	Agent: "shell",
	Kits:  &[]api.KitRefArgs{{Ref: "ghcr.io/acme/agent-kit:1"}},
	Start: ptr(true),
})
```

A kit reference is a registry reference, or `oci-layout:/path[:tag]` for
an OCI layout on the daemon host. An `oci-layout:` reference needs the
`admin` scope. A sandbox with kits cannot also have a template: the image
comes from the workload kit.

The permissions of a kit sandbox come only from the kit descriptors. The
daemon does not use the `io.sandpit.agent.*` labels of a kit image, so a
kit image cannot add network rules or credential services. The sandbox
gets the default rules and services of its agent.

The create does these steps:

1. It checks the references, the arguments and the organisation policy
   (`kits_allowed`).
2. It pulls each kit that is not in the kit store.
3. It composes the kits. Each capability request is selected or skipped.
4. It checks the selected capability types against the organisation
   policy (`denied_kit_capabilities`).
5. It compares the permissions of the kits with the grant of the kits (see
   [Permissions](#permissions-grants-and-approvals)).
6. It writes the composed image to the template store. This image is the
   template of the sandbox. `sandpit template ls` does not show it, and
   it stays while the sandbox uses it.
7. It gives the plan to the handler of each selected capability type.
8. It writes the kit state of the sandbox.

The kits are fixed when you make the sandbox. A create with the same
agent, workspace, kits and arguments uses the sandbox that exists.
`sandpit run` with the name of a kit sandbox and other kits stops, and
tells you to recreate the sandbox. A
create with the name of a kit sandbox and other kits, other arguments,
other `reject_capabilities` or other `kit_options` fails with the code
`conflict`. To change the kits, recreate the sandbox (see
[Recreate](#make-a-sandbox-again-recreate)).

## Permissions: grants and approvals

The selected capability requests of the kits give a **permission
surface**: the hosts that the sandbox can connect to, the credentials, the
ports, the host paths and the other services. A **grant** records a
surface that you approved for a set of kits. A **widening** is an entry of
the surface that the grant does not cover.

- `sandpit kit inspect REF...` (`POST /v1/kits/inspect`) shows the
  capabilities and the surface of kits, and the widenings against the
  stored grant. It makes nothing.
- `sandpit kit grant REF...` (`PUT /v1/kits/grants`) shows the same
  summary, asks, and stores a grant for the kits. It needs the `admin`
  scope. With no terminal, or with `--no-input`, give `--yes`.
- `sandpit kit grants` lists the grants. `sandpit kit revoke ID` removes a
  grant. The next create with these kits asks again.

Give the kits to `kit inspect` and `kit grant` as to `--kit`: the workload
kit first, each with its arguments.

When the kits of a create have widenings:

- With approvals on (`approvals.enabled: true`), the daemon asks a kit
  approval. The approval shows the widenings. The answer `once` applies to
  this create only. The answer `always` also stores a grant. An answer can
  turn off optional capabilities. A deny stops the create.
- With approvals off, the create fails with the code `forbidden` and the
  reason `kit_approval_required`. The hint gives the kits to approve.

When `sandpit create`, `sandpit run` or `sandpit recreate` waits for a
kit approval of its sandbox:

- In a terminal, the command shows the widenings and asks. `y` allows
  this create only. `a` allows and stores a grant. `N`, the default,
  denies. After an allow, the command asks about each optional type. An
  optional type stays off when you do not answer `y`.
- With `--no-input`, the command denies the approval. The create fails
  with the reason `kit_approval_required`.
- When stdin is not a terminal, the command does not answer. It tells you
  how to answer with `sandpit approvals`, `sandpit approve ID` and
  `sandpit deny ID`.

To answer an approval, the token needs the `admin` scope. To make a kit
sandbox with no question, store a grant first with `sandpit kit grant`.

The surface of an approval never goes into a log or an error, because it
can hold argument values.

## Kit options

`kit_options` gives host values to some capability types. The flags of
`sandpit create`, `sandpit run` and `sandpit recreate` set them:

| Field | Flag | Value |
| --- | --- | --- |
| `ssh_agent_socket` | `--kit-ssh-agent-socket` | The host SSH agent socket for `ssh-agent@1`. |
| `ssh_known_hosts` | `--kit-ssh-known-hosts` | A host `known_hosts` file for `ssh-agent@1`. |
| `git_identity_config` | `--kit-git-identity-config` | The host Git configuration file for `git-identity@1`, or `off`. |
| `docker_auth_config` | `--kit-docker-auth-config` | The host Docker configuration file with the registry credentials for `docker-auth@1`. |
| `skills_host_mode` | `--kit-skills-host-mode` | `readonly`, `off` or empty for `agent-skills@1`. |
| `skills_host_store` | `--kit-skills-host-store` | The host folder of the skill store. |
| `open_url_isolated` | `--kit-open-url-isolated` | `true` keeps the URLs of `open-url@1` in the sandbox. |
| `open_url_budget` | `--kit-open-url-budget` | The largest number of URLs that `open-url@1` opens on the host, from 0 to 10000. 0 is the default. |
| `clipboard_isolated` | `--kit-clipboard-isolated` | `false` lets `clipboard@1` use the host clipboard. The default is `true`. |

Each path must be an absolute, clean path on the daemon host. The
command makes a relative path absolute. A field with
a host path needs the `admin` scope. A token with the `run` scope gets the
code `forbidden`.

## Starts and kit phases

Each start of a kit sandbox runs the **kit phases** in this order:

1. The **policy** step of the install phase: the host part of the install
   phase, for example the network rules and the credentials of the
   install hooks. It runs before the guest boots.
2. The **kit.install** step: the install hooks of the kits run in the
   guest.
3. The **policy** step of the runtime phase: the install rules and the
   install credentials go, and the runtime ones apply.
4. The **kit.start** step: the guest writes the kit files, runs the
   startup hooks and starts the workload.

Steps 1 to 3 run until the install is complete. The sandbox then has the
phase `runtime`. A restart runs only the policy step of the runtime phase
and the kit.start step. A restart keeps the lock and the selection of the
kits.

The agent session of a kit sandbox starts after the kit phases.

Each step sends a `kit.phase` event when it starts and when it ends. The
event has the phase (`install` or `runtime`), the step and the state
(`started`, `done` or `failed`).

A step that fails stops the sandbox, which gets the `error` state. The
error gives the kit, the number of the hook and its exit code. It never
gives the output of the hook. Start the sandbox again, or recreate it.

The guest agent of this version does not run the kit hooks yet. A kit with
install hooks, startup hooks or kit files cannot start: the error has the
reason `kit_capability_unsupported`.

## Make a sandbox again (recreate)

`sandpit recreate NAME` makes the root disk of a kit sandbox again from its
kits:

```sh
sandpit recreate my-kit-box
sandpit recreate my-kit-box --kit ghcr.io/acme/agent-kit:2
sandpit recreate my-kit-box --reject-capability clipboard@1
sandpit recreate my-kit-box --reject-capability ''
```

`--kit` gives new kits. `--reject-capability` gives the optional types to
turn off, and `--reject-capability ''` turns them all on again. A
`--kit-*` flag replaces all the kit options of the sandbox. With no flag,
the sandbox keeps its kits, the types that it turned off and its kit
options.

With the API, `POST /v1/sandboxes/{id}/recreate` starts an operation of
the kind `sandbox.recreate`. The body is optional:

| Field | Value |
| --- | --- |
| `kits` | New kits with their arguments. The default is the kits of the sandbox. |
| `reject_capabilities` | The optional types to turn off. The default keeps the types that the sandbox turned off. An empty list turns them on again. |
| `kit_options` | New kit options. The default keeps the options of the sandbox. |

A recreate:

1. Pulls the kits again, so that a tag that moved gives the new kit. A kit
   that the store has stays in use when the pull fails.
2. Composes the kits again, and checks the organisation policy.
3. Compares the new surface with the surface of the sandbox. A surface
   that the sandbox had needs no new approval. A wider surface needs a
   grant or a kit approval, as at create: the approval shows the
   widenings against the stored grant of the kits.
4. Writes the new composed image to the template store.
5. Stops the sandbox if it runs, and removes the changes to its root file
   system.
6. Starts the sandbox again if it ran before. The install phase runs
   again.

The sandbox keeps its ID, its name, its workspace and its kit volumes.
On the gVisor backend, it also keeps its Docker data.

A recreate refuses:

- a sandbox in clone mode with a clone, because the clone is on the root
  disk. Push the changes first, then remove the sandbox and make it again.
- a sandbox in review mode on a microVM backend, because the changes are
  on the disk image. Apply or discard them first.

On a microVM backend, the root disk is one disk image. A recreate makes a
new empty disk image, so the Docker data of the sandbox also goes.

## Kit state

`sandpit kit selection NAME` shows the kit state of a sandbox: its kits
with the names of their arguments, the kit phase, the selected and the
skipped capability requests with the reason, and the permission surface.
`--json` gives the kit state as JSON. `sandpit inspect NAME` shows the kits
and the kit phase.

`GET /v1/sandboxes/{id}/kit` gives the kit state of a sandbox:

- `refs`: the kits with the names of their arguments. Each value is
  `[redacted]`.
- `lock`: the lock of the composition, with the digest of each kit. Each
  argument value is `[redacted]`. A restart, and a recreate of kits that
  did not change, keep it.
- `selection`: the selected and the skipped capability requests of each
  kit.
- `surface`: the permission surface of the selected requests.
- `phase`: `install` or `runtime`.

The daemon keeps the full kit state, with the argument values, in
`<data>/sandboxes/<id>/kit.json` with the mode 0600.

## Kit commands

| Command | What it does |
| --- | --- |
| `sandpit kit pull REF` | Pulls a kit into the kit store. |
| `sandpit kit ls` | Lists the kits in the kit store. |
| `sandpit kit inspect REF...` | Shows the capabilities and the permissions of kits. |
| `sandpit kit rm REF\|ID...` | Removes kits that no sandbox uses. |
| `sandpit kit selection NAME` | Shows the kit state of a sandbox. |
| `sandpit kit grants` | Lists the kit grants. |
| `sandpit kit grant REF...` | Stores a grant for the permissions of kits. |
| `sandpit kit revoke ID...` | Removes kit grants. |
| `sandpit kit volumes ls [--sandbox NAME]` | Lists the volumes of kits (`volume@1`). |
| `sandpit kit volumes rm VOLUME... [--sandbox NAME]` | Removes volumes of kits and their data. |
| `sandpit kit host-mounts ls [--ref REF]` | Lists the host folders of kits (`host-mount@1`). |
| `sandpit kit host-mounts rm ID...` | Removes host folders of kits and their data. |
| `sandpit recreate NAME` | Makes a kit sandbox again from its kits. |

The display names, the descriptions and the permissions come from the
kits. The commands show each control character and each bidi control in
them as an escape, for example `\x1b` or `\u202e`. See
[the command reference](cli.md) for all the flags.

## Organisation policy

The organisation policy can limit kits:

- `kits_allowed` gives the kits that a sandbox can use. An empty list
  allows no kit.
- `denied_kit_capabilities` gives the capability types that a sandbox
  cannot use.

The daemon checks these limits at each create, start and recreate. A kit
or a type that the policy does not allow gives the code `forbidden` and
the reason `org_locked`. When the policy changes after the create, the
sandbox cannot start. Recreate it with other kits, or turn the type off.

## Limits

| Limit | Value |
| --- | --- |
| Kits of a sandbox | 32 |
| Types in `reject_capabilities` | 128 |
| Size of the kit state | 1 MiB |
| Length of a path in `kit_options` | 4096 bytes |
| Time of the kit.install step | 30 minutes |
| Time of the kit.start step | 10 minutes |

## Correct problems

| Problem | What to do |
| --- | --- |
| `kit_approval_required` | Inspect the kits with `sandpit kit inspect REF...`, and store a grant with `sandpit kit grant REF...`. Or turn approvals on, and approve the kits in a terminal. |
| `kit_capability_unsupported` | The daemon does not support a required type of the kits. Use other kits. For an optional type, turn it off with `reject_capabilities`. |
| `org_locked` | The organisation policy does not allow the kit or the type. Ask your administrator, or use other kits. |
| The kit state of the sandbox is missing or not valid. | Recreate the sandbox and give its kits with their arguments again. |
| The image of the kits of the sandbox is not on the host. | Recreate the sandbox. |
| A kit step failed. | Read the error: it gives the kit, the number of the hook and its exit code. Correct the kit or its arguments, then start the sandbox again or recreate it. |
