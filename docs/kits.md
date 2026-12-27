# Kits

This page explains kits: what a kit is, how to write your first kit, how to
make a sandbox from kits, how to build a kit from a folder, the permissions
of kits (grants and approvals), what occurs at each start of a kit sandbox,
the capability types that Sandpit applies, how to make a kit sandbox again
(recreate), how to move a kit sandbox, the organisation policy, the limits,
the conformance suites and how to correct problems.

You can use kits with the `sandpit` command, the API or the Go SDK. Each
section gives the command first, then the API. See
[Kit commands](#kit-commands) for a list of the commands.

## What a kit is

A kit is an OCI image with a kit descriptor in the image annotation
`vnd.docker.sandbox.kit.descriptor`. The descriptor follows the Docker
Sandbox Kit Specification v3. This version of Sandpit uses version
3.0.0-m.14 of the specification. `GET /v1/system/info` gives the version in
`kit_spec_version`.

There are two kinds of kit:

- A **workload kit** gives the image of the sandbox: its root file system,
  its environment and its command. A set of kits has at most one workload
  kit, and it is the first kit of the list.
- A **mixin kit** adds to the workload kit, for example files or
  capability requests. A mixin kit can also add to a built-in agent, such
  as `claude`. See [Add kits to an agent](#add-kits-to-an-agent).

A kit asks for **capabilities**. Each capability request has a type, for
example `network-policy@2` or `credential@1`. The daemon applies only the
types that it supports. `GET /v1/system/info` gives these types in
`kit_capabilities`. See [Capability types](#capability-types).

- A required request of a type that the daemon does not support stops the
  create. The error has the reason `kit_capability_unsupported` and names
  the type.
- An optional request of such a type is skipped. The selection record of
  the sandbox shows it (see [Kit state](#kit-state)).
- You can turn off an optional request with `reject_capabilities`.

A kit can declare **arguments**, for example a token. You give the values
with the reference of the kit. The values are private: no log, event,
error or API answer shows them.

## Your first kit

A kit is a folder with a **descriptor** in YAML. The descriptor gives the
kind of the kit, its arguments and its capability requests. A recipe in
the Dockerfile format gives the content. The files of this section are in
the folder [`examples/kits`](../examples/kits) of the repository.

### Make a workload kit

1. Make the folder `hello`.
2. Write the descriptor `hello/hello.yaml`:

   ```yaml
   # syntax=docker/sandbox-kit:3
   schemaVersion: "3"
   kind: workload
   displayName: Hello
   description: A small shell environment with Git, curl and a greeting
   version: "1.0.0"
   provides: ["hello@1.0.0"]

   args:
     greeting:
       description: The name in the greeting
       default: world
       pattern: "^[a-z]+$"
       buildArg: GREETING

   capabilities:
     # The host starts the agent. The image user runs it.
     - type: com.docker.sandbox/sbx@1

     # The only network access of the sandbox: read the Alpine packages.
     - type: com.docker.sandbox/network-policy@2
       config:
         runtime:
           allow:
             - hosts: [dl-cdn.alpinelinux.org]
               methods: [GET, HEAD]
   ```

3. Write the recipe `hello/hello.dockerfile`. The recipe has the name of
   the descriptor:

   ```dockerfile
   FROM alpine:3.22
   ARG GREETING=world
   # A workload with sbx@1 needs bash and an image user. The other packages
   # are the tools of this kit.
   RUN apk add --no-cache bash ca-certificates curl git \
    && adduser -D -u 1000 -s /bin/bash agent \
    && echo "hello ${GREETING}" > /etc/motd
   USER agent
   WORKDIR /home/agent
   ENTRYPOINT ["bash"]
   CMD ["-l"]
   ```

4. Build the kit:

   ```sh
   sandpit kit build -t hello-kit:1 --arg greeting=there ./hello
   ```

5. Make a sandbox from the kit:

   ```sh
   sandpit run shell --name hello-box --kit hello-kit:1
   ```

   The command shows the permissions of the kit and asks. Type `y` to
   store a grant and to make the sandbox.

6. In the sandbox, run `cat /etc/motd`. The output is `hello there`.

You can also give the folder to `--kit`: `--kit ./hello,greeting=there`
builds the kit when it changed. The build needs `alpine:3.22` from Docker
Hub and the packages of `dl-cdn.alpinelinux.org`.

### Add a mixin kit

A mixin kit adds files and permissions to a workload kit. This mixin adds
the command `zen`, and allows the one request that the command makes:

1. Make the folder `zen`.
2. Write the descriptor `zen/zen.yaml`. A small recipe can be in the
   descriptor, in the field `build`:

   ```yaml
   # syntax=docker/sandbox-kit:3
   schemaVersion: "3"
   kind: mixin
   displayName: Zen
   description: The command zen, which prints a line from the GitHub API
   version: "1.0.0"
   provides: ["zen@1.0.0"]

   # The files that the mixin adds to the workload.
   build: |
     FROM scratch
     COPY --chmod=755 zen /usr/local/bin/zen

   capabilities:
     # The one request that the command makes.
     - type: com.docker.sandbox/network-policy@2
       config:
         runtime:
           allow:
             - hosts: [api.github.com]
               methods: [GET]
               paths: [/zen]
   ```

3. Write the file `zen/zen`:

   ```sh
   #!/bin/sh
   # Print a line from the GitHub API. The workload must have curl.
   exec curl -fsS https://api.github.com/zen
   ```

4. Make a sandbox from the two kits. Give the workload kit first:

   ```sh
   sandpit run shell --name zen-box --kit ./hello --kit ./zen
   ```

5. In the sandbox, run `zen`. Each other request to `api.github.com` gets
   an error, because no kit allows it.

### Learn more

- [Kit Specification v3](https://github.com/docker/sandbox-kit-spec/tree/v3.0.0-m.14/docs/spec):
  the fields of the descriptor and the configuration of each capability
  type.
- [Building kits](https://github.com/docker/sandbox-kit-spec/blob/v3.0.0-m.14/docs/building-kits.md):
  recipes, arguments and sets.
- [Capability types](#capability-types): what Sandpit does with each type.
- `sandpit kit inspect ./hello` shows the capabilities and the permissions
  of a kit, and makes no sandbox.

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
these kits. `--template` does not work with a workload kit, and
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
`admin` scope. A sandbox with a workload kit cannot also have a template:
the image comes from the workload kit.

The permissions of a sandbox with a workload kit come only from the kit
descriptors. The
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
   it stays while a sandbox uses it. The image holds a full root file
   system. When no sandbox uses it, the daemon removes it: after the
   remove of the last sandbox that used it, after a recreate that gives
   the sandbox new kits, and after a create that fails. The next create
   with the same kits makes it again.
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

## Add kits to an agent

You can add mixin kits to a built-in agent, and to an agent of an
[agent file](agents.md) that has no kits of its own. Do not give a workload
kit. The agent takes its place:

```sh
sandpit run claude --kit ./lint-kit --kit ghcr.io/acme/tools-kit:2
```

The sandbox uses the template of the agent, and the files of the kits come
on top of it. To use other tools of your own, also give `--template`. That
template must not come from a workload kit.

The kits add to the agent, and take nothing away:

- The agent keeps its login, its command, its default network rules and its
  setup. `kit.start` hooks of the kits run before the agent starts.
- The network rules of a kit add to the network preset of the sandbox. In a
  sandbox with a workload kit, the rules of the kits replace the preset.
- A skill of a kit (`agent-skill@1`) goes in the skills folder of the agent,
  for example `~/.claude/skills`.
- The template of the agent keeps its Docker Engine. A kit with `dockerd@1`
  or `privileged@1` gives the options of the engine.
- Your [personal setup](personal.md) and the option `--ask` work as in a
  sandbox with no kits.

The permissions work as for each other kit. Sandpit shows them one time,
and stores the answer as a grant with the digest of each kit. When a new
version of a kit asks for more, Sandpit asks again. See
[Permissions](#permissions-grants-and-approvals).

The agent has a name in the set of kits: `sandpit.invalid/agent/NAME:base`.
The lock file and the API of the kit state show it. You cannot give this
reference to `--kit`. The composition sees the agent as a kit that provides
`NAME` with the version of the agent. So a mixin kit that requires `claude`
works with `sandpit run claude`. It also works with an agent file that has
`extends: claude`.

To see the permissions, or to store a grant before the create, give the
agent:

```sh
sandpit kit inspect --agent claude ghcr.io/acme/tools-kit:2
sandpit kit grant --agent claude ghcr.io/acme/tools-kit:2
```

A project can name the kits in its `sandpit.yaml`. See
[Kits of an entry](environment-files.md#kits-of-an-entry).

Limits:

- Each kit is an image with a full descriptor, for the same architecture as
  the template of the agent.
- The composition finds a file that two kits have. It does not compare the
  files of a kit with the files of the agent template: the kit wins.
- `sandpit recreate NAME --kit REF` can change the mixin kits. It cannot
  change from an agent to a workload kit, or back. Make a new sandbox.
- `--pull` does not work with `--kit`.

## Build a kit from a folder

A **kit folder** holds a kit descriptor and the files of the kit.
`sandpit kit build DIR` builds the kit in a builder sandbox, so the host
needs no Docker. Then it puts the kit in the kit store of the daemon:

```sh
sandpit kit build ./hello
sandpit kit build -t ghcr.io/acme/hello-kit:1 --arg greeting=there ./hello
sandpit kit build --layout ./out ./hello
```

The command looks for the descriptor of the folder in this order:

1. `NAME.yaml` or `NAME.yml`. NAME is the name of the folder.
2. `NAME.dockerfile` with a `# kit:` block.
3. The only `*.yaml` or `*.yml` file that is a kit descriptor.
4. The only `*.dockerfile` or `Dockerfile` with a `# kit:` block.

You can also give the descriptor file. Its folder is then the build
context.

The builder sandbox:

- comes from `--base`. The default is the setting `templates.base_image`,
  which is the [base template](templates.md#base-templates) `docker` when you
  do not change it. The template must have Docker with buildx. When the
  setting is `slim`, the builder sandbox uses `docker`.
- uses the network policy of the host. The policy must allow Docker Hub
  for the frontend `docker/sandbox-kit:3.0.0-m.14`, and the registries of
  the images of the kit. The `balanced` preset allows Docker Hub and the
  common registries.
- pulls the images through the
  [registry mirror](templates.md#registry-mirror), which uses the registry
  logins of the host. Some images need a login, for example the Docker
  Hardened Images of `dhi.io`. The official example kits use these images.
  Log in on the host before you build such a kit: `docker login dhi.io`.
- gets none of your credentials: the registry logins stay on the host.
- stays on the host with the build cache, and the next build of the kit uses
  it. See [The build cache](templates.md#the-build-cache). `--no-cache` runs
  each step again. `--keep` gives you the builder sandbox as an ordinary sandbox, so
  that you can look for errors.

The reference of the kit:

- Without `-t`, the kit gets `sandpit.invalid/kit/NAME:HASH`. HASH is 12
  hex digits. It comes from the content of the folder, the descriptor, the
  build arguments and the frontend.
- `-t` gives a registry reference with no digest.
- The grant identity of `sandpit.invalid/kit/NAME:HASH` is
  `sandpit.invalid/kit/NAME`, so all folders with the same NAME share a
  grant. Use `-t` to give a kit a stable name.

`--arg NAME=VALUE` gives a build argument: an argument of the kit with
`buildArg`. Give the other arguments at create, with
`--kit DIR,NAME=VALUE`. Sandpit does not support build secrets. A required
`buildSecret` argument stops the build, and an optional one gives a
warning. To use a build secret, build the kit with `docker buildx build`
and a BuildKit secret, then use `sandpit kit pull`.

The CLI records each build in `kit-builds.json` in its data folder, with
the mode 0600. A record has the build key, the daemon ID, the reference and
the digest. It never has an argument value. When the kit store has the kit
of an earlier build with the same key, the command uses that kit and does
not build again. `--no-cache` builds again. A build with `--layout`, and a
set that names a kit with no digest, always build again.

`--layout OUT` also writes the kit as an OCI layout to the empty folder
OUT. In `index.json` of the layout, the entry of the kit has two
annotations:

- `org.opencontainers.image.ref.name` names the kit with the reference of
  `-t`, as you gave it. Without `-t`, it has the default reference.
- `io.containerd.image.name` has the full form of the reference, for
  example `docker.io/library/my-kit:1` for `my-kit:1`.

The command prints the name and the digest of the image. Tools that read
the layout find the kit by the name. For example, give the folder and the
name to `kit-tck validate --layout OUT NAME` (see
[Conformance](#conformance)). You can also copy the folder to another host.

You can give a kit folder or a Git URL to `--kit` of `run`, `create` and
`recreate`, and to `kit inspect` and `kit grant`. A value that starts with
`.`, `/` or `~/` is a kit folder. The command builds the folder first. The
question for a [sensitive folder](workspaces.md#sensitive-folders) comes
before the build. The build arguments go to the build. The other arguments
go to the daemon with the reference of the build. Two commands never build
the same folder at the same time: the second command waits, and then uses
the first build.

### Kits in a Git repository

Give the URL of the repository in the place of the folder:

```sh
sandpit run claude --kit "https://github.com/acme/kits#ref=COMMIT&path=lint"
sandpit kit build git@github.com:acme/lint-kit.git
```

- The URL starts with `https://` or `ssh://`, or it has the form
  `git@HOST:PATH`. After `#`, give a ref, or `ref=REF&path=FOLDER`. A ref is
  a branch, a tag or a full commit. With no ref, the kit comes from the
  default branch.
- The CLI gets the commit with the `git` program of your computer, so your
  Git logins work. It uses no hook, no submodule and no Git LFS file. Then
  it builds the folder in a builder sandbox, as each other kit folder.
- The CLI shows the full commit. The reference of the kit is
  `sandpit.invalid/kit/NAME:COMMIT-HASH`, with the first 12 characters of the
  commit.
- A branch or a tag can move to other content. A full commit always gives the
  same content. In `sandpit.yaml`, a Git kit needs a full commit.

### Publish a kit

`sandpit kit push` builds a kit and pushes it to an OCI registry:

```sh
sandpit kit push ./lint ghcr.io/acme/lint-kit:1
sandpit kit push --key ~/.ssh/kit_signing ./lint ghcr.io/acme/lint-kit:1
sandpit kit push oci-layout:./out ghcr.io/acme/lint-kit:1
```

- The first argument is a kit folder, a Git URL or an OCI layout on this
  computer. Push builds a folder and a Git URL first.
- The CLI pushes, not the daemon. It uses the registry logins of the Docker
  configuration on this computer.
- The image is for the architecture of the daemon host. For a kit with more
  architectures, use `docker buildx build`.
- `--key FILE` signs the kit with an OpenSSH private key, or with a PEM key
  that has no passphrase. The key stays on this computer. The signature has
  the format of cosign: `cosign verify --key` accepts it.

To make a key for signatures, run `ssh-keygen -t ed25519 -f kit_signing`.
Give the text of `kit_signing.pub` to the users of the kit, for their
[signature rules](#signatures). You cannot use an encrypted cosign key with
`--key`. Push the kit, then run `cosign sign --key cosign.key
REF@sha256:DIGEST`.

## Permissions: grants and approvals

The selected capability requests of the kits give a **permission
surface**: the hosts that the sandbox can connect to, the credentials, the
ports, the host paths and the other services. A **grant** records a
surface that you approved for a set of kits. A **widening** is an entry of
the surface that the grant does not cover.

For each credential, the surface has the service name and each host that
gets the value of the credential, as `SERVICE -> HOST`. These hosts are
the inject domains, the oauth resource hosts and the host of the oauth
token endpoint, in lower case. So a new version of a kit that sends a
credential to a new host has a widening, also when the service name stays
the same. The command shows it as, for example,
`New: credentials.runtime (credential@1): github -> uploads.example.com`.
A host with `*` is a pattern: the value goes to all hosts that match it.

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
- With approvals off, which is the default, the daemon refuses the create
  with the code `forbidden` and the reason `kit_approval_required`. In a
  terminal, `sandpit create`, `sandpit run`, `sandpit env up` and
  `sandpit recreate --kit` then show the widenings and ask one time. After
  `y`, the command asks about each optional type. An optional type stays off
  when you do not answer `y`. Then the command stores a grant, as `sandpit
  kit grant` does, and makes the sandbox. With no terminal, or with
  `--no-input`, the command fails. The hint gives the kits to approve.

When `sandpit create`, `sandpit run`, `sandpit env up` or `sandpit recreate`
waits for a kit approval of its sandbox:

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

### Kept volumes in an approval

A volume of `volume@1` stays on the host when its sandbox goes. A new
sandbox with the same name gets the volume again, with its data. The data
can come from an earlier sandbox, so Sandpit tells you about it:

- The kit approval of a create, a recreate or an import lists the kept
  volumes in `retained_volumes`, with the name, the path and the used
  size.
- `sandpit approvals` and the terminal approval show each kept volume as
  `Kept volume: PATH (volume NAME, SIZE)`.
- A new sandbox gets a warning that names its kept volumes.
- `sandpit kit selection NAME` shows the same lines for the kept volumes
  that the sandbox got again.

To start with empty volumes, remove the volumes with
`sandpit kit volumes rm` before the create.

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
| `open_url_budget` | `--kit-open-url-budget` | The number of URLs that `open-url@1` can open at once, from 0 to 10000. 0 gives the default, 5. One more URL comes each 12 seconds. |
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

The sandbox has the state `starting` until the kit phases end. Then it has
the state `running`, and the agent session starts. While the sandbox has
the state `starting`, you can run a command in it with `sandpit exec`, for
example to look at a hook that hangs. The MCP servers of the sandbox also
work in this state, so a hook can use them. `sandpit stop` ends the phases
and stops the sandbox. The next start then runs the open phases again.

When the daemon stops during a phase, the sandbox keeps running. The next
daemon goes on with the phase. No hook runs two times in one start of the
sandbox.

Each step sends a `kit.phase` event when it starts and when it ends. The
event has the phase (`install` or `runtime`), the step and the state
(`started`, `done` or `failed`).

A step that fails stops the sandbox, which gets the `error` state. The
error gives the kit, the phase (install or startup), the number of the hook
and its exit code. The number counts all the hooks of the phase, also the
hooks of the other kits and the background hooks. When a background hook
cannot start, the error gives only the step `kit.start`, and the log of the
guest agent has the number of the hook. The error never gives the output of
the hook, because it can have credentials. To find the cause:

- `sandpit logs NAME --source helper` shows the lines of the guest agent. A
  line such as `kit install hook 2: stopped at the time limit of 30m0s` tells
  if the hook started, how long it ran and if it stopped at its time limit.
- To see the output of the hook, run its command with `sandpit exec` in a
  sandbox without the kit.

Then start the sandbox again, or recreate it.

The guest agent runs the hooks and writes the kit files. A guest agent
that does not have a feature of the kits stops the start with the reason
`kit_capability_unsupported`. Update Sandpit, then recreate the sandbox.
See [Image user and hooks](#image-user-and-hooks-sbx1-lifecycle1).

## Capability types

`GET /v1/system/info` lists the types that the daemon applies in
`kit_capabilities`. The daemon claims some types only when the host can
apply them. For example, it claims `clipboard@1` only when the sandbox
clipboard can work.

| Type | What Sandpit does |
| --- | --- |
| `sbx@1` | Runs the workload, the hooks and the execs as the image user, and sets the sandbox variables. |
| `lifecycle@1` | Runs the install hooks, the startup hooks, the kit files and the launch command in the guest. |
| `long-running@1` | Keeps the workload running when an attach ends. |
| `auto-restart@1` | Starts the sandbox again after the host or the daemon stops. |
| `network-policy@1`, `network-policy@2` | Applies the network rules of the kits. |
| `credential@1` | Puts secrets of the secret store into the requests of the sandbox. |
| `docker-auth@1` | Puts registry logins into the requests of the sandbox. |
| `ssh-agent@1` | Gives a bounded SSH agent of the host. |
| `git-identity@1` | Writes the Git user name and email of the host. |
| `volume@1` | Gives storage that the sandbox keeps. |
| `host-mount@1` | Gives folders on the host that the kits keep. |
| `port@1` | Publishes TCP ports of the sandbox on the host. |
| `host-port@1` | Makes services on the host loopback address available in the sandbox. |
| `resources@1` | Sets the CPUs and the memory of the sandbox. |
| `guest-pid@1`, `privileged@1`, `fuse@1` | Change the confinement of the workload. |
| `dockerd@1` | Starts a Docker Engine in the sandbox. |
| `open-url@1` | Opens URLs of the sandbox in the browser of the host. |
| `clipboard@1` | Gives clipboard programs to the sandbox. |
| `agent-context@1`, `agent-context@2` | Writes the context of the kits into a profile file of the agent. |
| `agent-skills@1`, `agent-skill@1` | Gives skill folders and skills to the agent. |
| `agent-sessions@1`, `agent-sessions@2`, `agent-interactive-sessions@1`, `acp@1` | Runs the session verbs of the kits. |
| `kit-registry@1` | Serves the pulled kits to the sandbox as a read-only registry. |

Sandpit does not support `usb-device@1` and `kvm@1`. A required request
of these types stops the create with the reason
`kit_capability_unsupported`. An optional request is skipped.

### Image user and hooks (sbx@1, lifecycle@1)

With `sbx@1`, the image user (`USER` of the image config) runs the
workload, the hooks and the execs:

- The image config must set `USER`, as valid text of at most 512 bytes.
  Else the create fails with the reason `kit_invalid`.
- `/bin/sh` and `/bin/bash` must be programs that this user can run.
- `IS_SANDBOX`, `SANDBOX_NAME`, `SANDBOX_ID` and `WORKSPACE_DIR` come
  after all other environment layers. A value of the image or of `-e` for
  these names goes.
- `WORKSPACE_DIR` is the workspace folder of the agent. The workspace of
  a direct, review or clone sandbox stays at its host path. A sandbox
  with no workspace uses the `WORKDIR` of the image, or
  `/home/agent/workspace` when the image has no absolute `WORKDIR`.
- Sandpit does not map the UID of the image user to the host user. On
  Linux, the image user can write to the workspace only when the mode of
  the files permits it. On macOS, all files of the workspace belong to the
  image user in the sandbox, and to you on the host.

The hooks and the files of `lifecycle@1` apply in the guest, never on the
host:

- A hook gets only `PATH`, `HOME`, `HOSTNAME` and the variables that it
  declares. A declared variable comes from the image, from an argument of
  a kit (`env` of an argument), or from `-e`.
- A `${{ kit.env.NAME }}` value in a file path, a file body or a hook
  gets the final environment of the agent: the image, the arguments of
  the kits and `-e`. Without `sbx@1`, `HOME` is `/home/agent`. With
  `sbx@1`, the four names above have their sandbox values.
- When the daemon runs as root and root owns the workspace, the agent runs
  as root with the home folder `/root`. `kit.env.HOME` is still
  `/home/agent`, so the agent does not find the kit files there. Give the
  workspace to another user, or use a daemon that does not run as root.
- `sandpit kit inspect`, a stored grant and the plan of an import have no
  sandbox yet. They expand `kit.env` with the image and the arguments of
  the kits, with no value of `-e`. Without `sbx@1`, `HOME` is
  `/home/agent`. With `sbx@1`, `SANDBOX_NAME` and `SANDBOX_ID` are empty.
- A hook user of `0` or `root` runs as root. A hook user of `1000` or
  `agent` runs as the agent user. Sandpit refuses other users.
- By default, an install hook has a time limit of 30 minutes, and a
  startup hook 10 minutes. A hook that the guest stops at its time limit
  has the exit code 124. A hook that cannot start has the exit code 127.
- The guest keeps the last 256 KiB of the output of a hook. The daemon
  shows only the kit, the phase, the number and the exit code of a hook that
  fails.
- A kit file with no mode gets the mode 0600. A new folder gets the mode
  0700. A file with `overwrite: false` stays when it exists.
- Sandpit refuses a kit file with the setuid, setgid or sticky bit, and a
  file in a system path.
- A kit file cannot go into a folder of another user than the user of the
  agent or root. When the agent runs as root, all folders are permitted.

The agent session runs the `Entrypoint` and the interactive tail of
`lifecycle@1`. Without a tail, it runs the `Entrypoint` and the `Cmd` of
the image config. The agent arguments of a kit sandbox go at the end of
this command.

### Long-running workloads and restarts (long-running@1, auto-restart@1)

The workload of a `long-running@1` kit keeps running when an attach ends,
as each agent session does.

With `auto-restart@1`, a new daemon starts the sandbox again when the
sandbox ran at the time that the host or the daemon stopped:

1. The sandbox gets the state `starting` for about 2 seconds.
2. The daemon starts the sandbox. The startup hooks run again.

A stop in the 2 seconds cancels the restart. When the daemon stops in
these 2 seconds, the next daemon starts the sandbox. The daemon tries
once: when the start fails, the sandbox gets the `error` state. A sandbox
that you stopped stays stopped.

### Network rules (network-policy@1, network-policy@2)

The kits give network rules for the install phase and for the runtime
phase. The preset does not apply to such a sandbox: the kit rules and your
rules decide, and other traffic gets the rule `kit:default-deny`. See
[Kit rules](network-policy.md#kit-rules) for the order of the rules.

- The kit host pattern `*` becomes `**`.
- A kit cannot allow an IP address, an address range or a name of the
  sandbox network (`*.sandpit.internal`).
- A `network-policy@2` entry with methods or paths allows only those HTTP
  requests.

### Credentials (credential@1)

A kit asks for a credential by its service name. The value comes only from
the secret store: the secret of the service in the sandbox scope, else in
the global scope. A value with fewer than 8 bytes counts as missing. For a
built-in service, an AWS key or an OAuth record counts as missing.

A service name that is not a built-in service gets a kit secret. Set it
in the scope of the sandbox:

```sh
sandpit secret set acme-token --sandbox my-kit-box
```

The daemon accepts the name only when a kit credential of the sandbox
uses it. In the global scope, the name must be in a kit credential of a
sandbox or of a kit on the host. A kit secret has no host and no guest
variable. See [Kit credentials](credentials.md#kit-credentials).

The guest never gets the value. It gets the placeholder `sandpit-kit-`
and 32 letters and digits. The gateway puts the value into the requests
that the inject rules of the kit select:

- The inject rules work only over TLS.
- `header` with no `format`, or with `%s`, writes the value. `header` with
  `format` writes the format with the value in place of `%s`. `%%` is a
  percent sign.
- `scheme: basic` writes `Authorization: Basic` for `username:value`.
- The request loses only the header of the rule of its host.

The placeholder or the value in a request to another host, in plain HTTP
or after the phase of the credential is a credential misuse. The gateway
denies the request with the rule `builtin:credential-misuse`. The record
names the binding `kit:SERVICE`.

The placeholder is the same in the two phases and after a restart. It goes
into each hook that declares the variable. A runtime credential also goes
into the workload and each exec. A binding is active only in the phases of
its request, and a stop makes all kit bindings inactive. In a kit sandbox,
only the inject rules and the phases of the kits decide where the value
goes. You approve each of these hosts (see
[Permissions](#permissions-grants-and-approvals)). A custom secret with
the same name binds no host.

The create warns for each kit credential with no secret. A start fails
with the code `conflict` and the reason `kit_credential_missing` when a
required credential of a phase that the start runs has no secret. An
optional credential with no secret gets no variable, and the sandbox gets
a warning.

A credential with the `oauth` form gets its tokens from a login in the
sandbox, through the token endpoint of the kit:

- The guest gets only the sentinels of the kit. The defaults are
  `kit-oauth-access-SERVICE-proxy-managed` and
  `kit-oauth-refresh-SERVICE-proxy-managed`.
- The token endpoint must give the tokens in the top fields of a JSON object.
  The guest gets no other token answer, for example XML, a form or a token in
  a nested object. The login then fails with the status 502 and the error
  `server_error`. If the token endpoint supports more than one format, the
  program must ask for JSON with the header `Accept: application/json`.
- Give the path of the token endpoint. With no path, each request to its host
  counts as a login, except a `GET` with no parameters. A request to another
  path of the host then fails too when the answer is not a JSON object or a
  form.
- The gateway keeps the tokens of the login in the sandbox scope of the
  secret store.
- A start after a login writes the credential file of the kit with the
  sentinels and the mode 0600. `~/` is the home folder of the workload
  user. The `expiresAt` value is in Unix milliseconds.
- Sandpit refuses oauth passthrough. A required request fails the create,
  and an optional request is skipped with a warning.
- The blocked endpoints of the built-in OAuth providers also apply.

`sandpit template save` removes the values and the placeholders of kit
credentials from the template.

### Registry logins (docker-auth@1)

`docker-auth@1` gives registry logins to the clients in the sandbox, for
example Docker. The logins come from the Docker configuration file of
`--kit-docker-auth-config` (`kit_options.docker_auth_config`). Without it,
they come from the Docker configuration and the credential helpers of the
daemon user. A login must have a user name and a password, or an `auth`
value. An identity token or a registry token does not work.

- The guest gets `/run/sandpit-docker/config.json` with placeholder logins
  only. `DOCKER_CONFIG=/run/sandpit-docker` goes to the workload, to each
  exec and to each hook that declares `DOCKER_CONFIG`.
- The gateway puts the real login only into HTTPS requests on port 443.
  These requests go to the token service that the registry names in a
  `Bearer` challenge, or to the registry API (`/v2/`) after the registry
  asks for a `Basic` login.
- The guest gets token placeholders, never the tokens.
- A required registry with no login fails the create or the start with the
  reason `kit_credential_missing`. An optional registry with no login is
  skipped.
- The placeholders end when the sandbox stops. A restart makes new
  placeholders.
- The registry mirror does not use these logins. A private image comes
  from the registry through the gateway.

### SSH agent and Git identity (ssh-agent@1, git-identity@1)

`ssh-agent@1` gives the socket `/run/sandpit-ssh/agent.sock`.
`SSH_AUTH_SOCK` goes to the hooks of a granted phase that declare it. With
a runtime grant, it also goes to the workload and each exec.

- The host agent is `kit_options.ssh_agent_socket`
  (`--kit-ssh-agent-socket`), else the setting `ssh_agent.socket`, else
  the known sockets.
- A bounded grant (`unrestricted: false`) signs SSHSIG data only in the
  namespaces of `sign`. It signs other data only as a login to a server of
  `authenticate`.
- A login needs a `session-bind@openssh.com` binding of the same agent
  connection to a host key of the server. The known hosts must give this
  key to the server.
- The known hosts come from `kit_options.ssh_known_hosts`
  (`--kit-ssh-known-hosts`), else from `~/.ssh/known_hosts` of the daemon
  user and `/etc/ssh/ssh_known_hosts`. `@revoked` lines apply.
  `@cert-authority` lines do not apply.
- The sandbox cannot add, remove or lock keys of the host agent.
- With an install grant only, the socket closes at the end of the install
  hooks.
- With no host agent, or when the organisation policy turns SSH agent
  forwarding off, a required request stops the create with the reason
  `kit_capability_unsupported`. An optional request is skipped.

`git-identity@1` reads only `user.name` and `user.email` from
`kit_options.git_identity_config` (`--kit-git-identity-config`), else from
the Git configuration of the daemon user. It does not follow an include.
The value `off` turns the Git identity off. The create pins the identity:
a restart and a recreate use the pinned values. The guest writes the
identity to `~/.gitconfig` of the workload user before the hooks.

### Volumes and host folders (volume@1, host-mount@1)

A kit volume is storage of the sandbox at a guest path:

- A block volume is a folder on the host disk, with no copy. When the
  host disk is lost, the volume is lost.
- A tmpfs volume is a folder in the runtime folder of the daemon. It is in
  RAM only when that folder is a tmpfs.
- The size of a volume is advisory. Sandpit keeps it and shows it, but
  does not enforce it.
- A block volume stays when its sandbox goes. A new sandbox with the same
  name gets it again. `sandpit rm` names the volumes that stay. See
  [Kept volumes in an approval](#kept-volumes-in-an-approval).
- A kept volume needs the same size, mode and tmpfs setting. To change one
  of them, remove the volume first.
- The volume name is the first 16 hex digits of the SHA-256 of the guest
  path.

A host-mount folder is a folder on the host that the kits keep. Its ID is
the same hash of the kit identity, a hyphen, and the volume name of the
path.

- A daemon that runs as root on Linux gives each new storage folder to the
  UID 1000, with the mode 0755. Other daemons use the mode 0777. A mode of
  the kit replaces the default.
- The API refuses to remove a volume or a host-mount folder that a running
  sandbox uses (`409 conflict`).
- Volumes and host-mount folders stay on the host. They do not move with
  the sandbox.
- A kit path must not be at, over or in `/var/lib/docker` of a sandbox
  with Docker.
- A kit path in a read-only mount of the sandbox is refused. A kit path in
  a read-write mount hides that part of the mount in the guest.
- On a microVM backend, a sandbox has at most 64 mounts and kit storage
  folders together.

`sandpit kit volumes ls` and `sandpit kit host-mounts ls` list them.
`sandpit kit volumes rm` and `sandpit kit host-mounts rm` remove them with
their data. `sandpit kit volumes prune` removes the volumes whose sandbox you
removed. It asks first, and `--dry-run` only shows them.

### Ports (port@1, host-port@1)

`port@1` publishes each TCP port of the kits on `127.0.0.1` of the host,
with a free host port. `sandpit port ls` shows it, and `sandpit port rm`
removes it. A UDP port gives the reason `kit_capability_unsupported`, or a
warning when the request is optional.

`host-port@1` makes a TCP or UDP service on the host loopback address
available on `127.0.0.1` in the sandbox. It applies before the install
hooks run, and it needs no network rule.

- The host service does not have to run at the start. A guest connection
  then fails, and a later connection reaches the service.
- The sandbox end is IPv4. The family `ipv6` or `dual` selects the host
  loopback address.
- A guest program that uses the sandbox port of a host port stops the
  start with the code `conflict`.
- Each connection or UDP flow gives one policy log record, with the path
  type `host-port` and the rule `kit:host-port`.
- Sandpit refuses a connection to the host address of a published port of
  a sandbox (rule `builtin:published-port`), and a TCP connection to the
  TLS listener of the daemon (rule `builtin:daemon-api`). No kit approval
  can allow them.
- The organisation policy applies to each new connection. When the policy
  is not valid or expired, Sandpit refuses the connection with the rule
  `org:invalid`. When the policy denies `host-port@1`, Sandpit refuses the
  connection with the rule `kit:host-port-removed`.
- A UDP flow ends after one minute with no datagram.
- A host port that the guest agent does not open in 30 seconds stops the
  start with the code `unavailable`.

### Resources and confinement (resources@1, guest-pid@1, privileged@1, fuse@1)

A kit workload gets the default capabilities of Docker, the default
seccomp filter of the guest agent and a new PID namespace. The
confinement applies to the startup hooks, the launch command and each exec
after `kit.start`. The install hooks run before it, and are not confined.

- `privileged@1` gives all capabilities and no seccomp filter.
- `guest-pid@1` keeps the PID namespace of the guest.
- `fuse@1` adds `CAP_SYS_ADMIN` and `/dev/fuse`.
- Sandpit refuses `privileged@1` and `fuse@1` with the reason
  `kit_capability_unsupported` when the backend check is not available,
  or when it lists `kit-privileged` or `kit-fuse` as a limited feature.

`resources@1` sets the CPUs (rounded up) and the memory (at least 64 MiB)
of the sandbox. A value of the create request stays, with a warning. A
request for more CPUs or more memory than the host has, or for a GPU,
stops the create when it is required. It gives a warning when it is
optional. On Linux, Sandpit compares the memory with the total memory of
the host. On other systems, it does not check the memory. A recreate
that fails before it records the new kits keeps the old resources.

### Docker Engine (dockerd@1)

`dockerd@1` starts a Docker Engine in the sandbox before the startup hooks
of the kits:

- The engine must answer `GET /_ping` in 2 minutes.
- `dockerd` gets no argument. It reads `/etc/docker/daemon.json` of the
  image. The registry mirror applies only through `hosts.toml`.
- When the workload user cannot use the socket, the socket gets the group
  of that user and the mode 0660.
- The guest keeps the log of the engine in `/var/log/sandpit-dockerd.log`.
- A kit sandbox gets a Docker Engine only from `dockerd@1`. The setting
  `docker` does not apply to it.
- With `autoStart: false`, the sandbox has the Docker storage and the
  elevation, and the kits start the engine.
- An organisation policy that turns Docker off refuses `dockerd@1` with
  the reason `org_locked`.

### Browser and clipboard (open-url@1, clipboard@1)

`open-url@1` sets `BROWSER=/run/sandpit-browser/bin/xdg-open` for the
workload, each exec and each hook that declares `BROWSER`. It puts that
folder first in `PATH`, so `xdg-open URL` also works.

- The daemon accepts only an absolute `http` or `https` URL with a host,
  of at most 8 KiB. It refuses a user name, a password, white space,
  control characters, backslashes and characters that are not ASCII.
- A host of the sandbox network, and a host that an explicit deny rule of
  the sandbox denies, are refused.
- `kit_options.open_url_isolated` (`--kit-open-url-isolated`) accepts the
  URLs and opens nothing on the host.
- The budget is `kit_options.open_url_budget` URLs at once (default 5),
  and one more URL each 12 seconds.
- The daemon opens a URL with `oauth.open_command`, else with `BROWSER`
  of the daemon, else with the program of the system. No shell runs.

`clipboard@1` gives the programs `wl-copy`, `wl-paste`, `xclip`, `xsel`,
`pbcopy`, `pbpaste` and `clip.exe` in `/run/sandpit-browser/clipboard`.
This folder is first in the `PATH` of the hooks, the workload and each
exec.

- By default (`--kit-clipboard-isolated`), the clipboard of a sandbox is
  the folder `kit-clipboard` in its data folder. It keeps one
  `text/plain` or `image/png` content, and it goes with the sandbox.
- With `--kit-clipboard-isolated=false`, the programs use the host
  clipboard: `wl-copy` and `wl-paste` (Wayland), `xclip` (X11), `pbcopy`
  and `pbpaste` (macOS, text only) or PowerShell (Windows, text only).
  With none of them, the daemon does not claim `clipboard@1`.
- The read filter of the kit applies to reads and type lists. The write
  filter applies to writes and clears. Content is at most 8 MiB.

### Agent context and skills (agent-context@1, agent-context@2, agent-skills@1, agent-skill@1)

`agent-context@1` and `agent-context@2` write a profile at
`directory/filename`. An entry with no directory writes the profile at
`filename` beside the workspace folder. An entry with no filename writes
no profile.

- At each start, Sandpit writes its part of the profile between the lines
  `<!-- sandpit:kit-context begin -->` and
  `<!-- sandpit:kit-context end -->`. It keeps all other text, the owner
  and the mode of the file. The part starts with the
  [facts about the sandbox](concepts.md#the-text-for-the-agent), unless the
  setting `agent_context` is `false`.
- Bodies that a kit gives on demand get a link in a Kits index. Inline
  bodies and mixin bodies go into `.sandpit-kits/NN-KIT.md` beside the
  first profile.
- A new profile belongs to the workload user, with the mode 0644. A
  profile of more than 4 MiB, a link, a folder, or a file of another user
  stops the start.
- Selected `agent-context@1` and `agent-context@2` requests do not
  compose. The grant and the create fail with the reason `kit_invalid`.

`agent-skills@1` gives skill folders. `agent-skill@1` shows each skill as
a link `FOLDER/NAME` in each skill folder.

- `kit_options.skills_host_store` (`--kit-skills-host-store`) gives the
  host skill store. It mounts read-only at each skill folder whose mode is
  not `off`. Sandpit never gives write access to the host skill store.
- `--kit-skills-host-mode off` turns the store off. A missing or empty
  store is not an error.
- Give the real path of the store. A path with a symbolic link in it, or
  a store in a Sandpit folder, stops the create with the reason
  `kit_invalid`.
- A required skill with no skill folder, or with the name of an entry of
  the mounted store, stops the create. The same applies to the name of an
  entry that the image has in the skill folder below the mount of the
  store. An optional skill is skipped.

### Sessions (agent-sessions@1, agent-sessions@2, agent-interactive-sessions@1, acp@1)

`sandpit exec NAME -- sandpit-session VERB` runs a session verb of the
kits. The verbs are `prompt`, `resume`, `continue`, `list`, `new`,
`picker` and `acp`.

- `sandpit-session --interactive VERB` runs the interactive form of
  `prompt`, `resume` or `continue`. It, `new` and `picker` need
  `sandpit exec -it`.
- A verb takes SESSION-ID first when its tail has `{{.SessionID}}`, then
  PROMPT when its tail has `{{.Prompt}}`.
- A verb that the kits do not declare fails with "the operation is not
  supported".
- `sandpit-session acp [AGENT]` needs `sandpit exec -i` and no terminal.
  An ACP agent applies only when a kit of the sandbox provides its agent.
- A session verb runs only after the kits of the sandbox started.
- The MCP tool `agent_run` runs the `prompt` verb of the kits.

The session types add nothing to the permission surface, the network
policy or the credentials.

### Kit registry (kit-registry@1)

`kit-registry@1` serves the kits that the kit store pulled from a
registry, read-only (`GET` and `HEAD`). The address is in
`SANDPIT_KIT_REGISTRY` (`127.0.0.1:27411`). The path has the repository:
`/v2/ghcr.io/acme/kit/manifests/1` gives `ghcr.io/acme/kit:1`.

It does not serve a template, a kit from an OCI layout or a kit from a
registry with a port. A container of the Docker Engine of the sandbox with
its own network cannot reach it.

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
7. Removes the old composed image when no sandbox uses it. After a
   recreate that fails, the daemon removes the new image when no sandbox
   uses it.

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
- `surface`: the permission surface of the selected requests. It shows
  each entry as the approval and the stored grant show it, also an entry
  that comes from an argument value (for example a host path or a host
  port).
- `phase`: `install` or `runtime`.
- `retained_volumes`: the kept volumes of an earlier sandbox with the same
  name that the sandbox got again.

The daemon keeps the full kit state, with the argument values, in
`<data>/sandboxes/<id>/kit.json` with the mode 0600.

## Move a kit sandbox

A kit sandbox can move to another host with `sandpit move` or
`POST /v1/sandboxes/import`. The bundle has the kits with their
arguments, the lock, the SHA-256 of the permission surface, the
capability types that you turned off and the kit phase. The bundle holds
the argument values, so keep it private.

The target host:

- finds each kit in its kit store by the digest of the lock. It pulls a
  registry kit that it does not have by that digest. The sandbox then
  names the kit by its digest. Run `sandpit recreate NAME --kit REF` to
  use a tag again.
- does not read the folder of an OCI layout kit, and does not build a
  kit. Pull or build such a kit on the target first. Else the plan has the
  problem `kit_missing` (`409 conflict`).
- needs its own grant or approval for the kits. With approvals off and no
  grant, the plan has the problem `kit_approval_required`. `sandpit move`
  does not show the approval. Answer it on the target, for example with
  `sandpit --host HOST approvals`, or store a grant there first with
  `sandpit kit grant`.
- keeps the kit phase when the kits have the same permissions on the two
  hosts. Else the install phase runs again at the first start.

These parts do not move:

- Kit volumes, kit host-mount folders and kit options. The sandbox gets
  empty volumes, the host-mount folders of the target and the default kit
  options. When the target has kept volumes of an earlier sandbox with the
  same name, the sandbox gets them again, and the plan warns.
- The secret values of kit credentials. The plan names the secret of each
  kit credential that has no global secret on the target. Set it with
  `sandpit secret set NAME`.

An import refuses a bundle whose template is a kit.

## Kit commands

| Command | What it does |
| --- | --- |
| `sandpit kit pull REF` | Pulls a kit into the kit store. |
| `sandpit kit build DIR\|URL` | Builds a kit from a kit folder or a Git repository in a builder sandbox, and puts it in the kit store. |
| `sandpit kit push DIR\|URL\|oci-layout:PATH REF` | Pushes a kit to a registry, and signs it with `--key`. |
| `sandpit kit ls` | Lists the kits in the kit store. |
| `sandpit kit inspect REF...` | Shows the capabilities and the permissions of kits. |
| `sandpit kit rm REF\|ID...` | Removes kits that no sandbox uses. |
| `sandpit kit selection NAME` | Shows the kit state of a sandbox. |
| `sandpit kit grants` | Lists the kit grants. |
| `sandpit kit grant REF...` | Stores a grant for the permissions of kits. |
| `sandpit kit revoke ID...` | Removes kit grants. |
| `sandpit kit volumes ls [--sandbox NAME]` | Lists the volumes of kits (`volume@1`). |
| `sandpit kit volumes rm VOLUME... [--sandbox NAME]` | Removes volumes of kits and their data. |
| `sandpit kit volumes prune [--dry-run]` | Removes the volumes of sandboxes that you removed. |
| `sandpit kit host-mounts ls [--ref REF]` | Lists the host folders of kits (`host-mount@1`). |
| `sandpit kit host-mounts rm ID...` | Removes host folders of kits and their data. |
| `sandpit recreate NAME` | Makes a kit sandbox again from its kits. |

The display names, the descriptions and the permissions come from the
kits. The commands show each control character and each bidi control in
them as an escape, for example `\x1b` or `\u202e`. See
[the command reference](cli.md) for all the flags.

## Signatures

A signature rule says that the kits of a publisher need a signature of a key
that you know. Put the rule in `settings.yaml`:

```yaml
signatures:
  - images: ["ghcr.io/acme/**"]
    keys: ["ssh-ed25519 AAAA..."]
```

The daemon then refuses a kit with a reference that matches and with no
signature of the key: at a pull, and at a create with a kit that is in the
store. The same rule applies to templates. See
[Signatures](configuration.md#signatures).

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

The policy can also have [signature rules](#signatures). They add to the
rules of the user. The daemon checks them at each pull, create and recreate,
not at a start.

## Limits

| Limit | Value |
| --- | --- |
| Kits of a sandbox | 32 |
| Types in `reject_capabilities` | 128 |
| Size of the kit state | 1 MiB |
| Length of a path in `kit_options` | 4096 bytes |
| Time of the kit.install step | 30 minutes |
| Time of the kit.start step | 10 minutes |
| Size of a kit descriptor | 512 KiB, with a warning above 64 KiB |
| Size of a kit manifest | 4 MiB |
| Layers of one kit | 128, and 16 GiB together |
| Layers of a composition | 500 |
| Files in the layers of a composition | 250000 entries, with 1000000 path elements and 32 MiB of names together. A layer counts again for each kit that has it. |
| Install hooks and startup hooks of a composition | 64 |
| Kit files of a composition | 256, each at most 1 MiB |
| Entries of a permission surface or a grant | 4096 |
| Kit grants | 1000, in at most 4 MiB. The oldest grant goes first. |
| Entries of a kit folder for `kit build` | 20000, with 4 GiB of files and 64 folder levels |
| Build arguments of `kit build` | 128, each value at most 4096 bytes |
| Records in `kit-builds.json` | 256, in at most 4 MiB. The oldest record goes first. |
| Profile of `agent-context@1` or `@2` | 4 MiB |
| Content of `clipboard@1` | 8 MiB |
| URL of `open-url@1` | 8 KiB |

## Conformance

The Kit Specification has two conformance suites, in the program
`kit-tck`. The repository runs them against Sandpit:

- The **runtime suite** (`kit-tck runtime`) makes sandboxes from the test
  kits of the suite, and checks each capability type that the runtime
  claims. The checks of the other types skip.
- The **validator suite** (`kit-tck validate`) checks a kit image. Sandpit
  runs it on kits that `sandpit kit build --layout` makes. The script gives
  the suite the reference of `-t`, which names the kit in the layout.

### Run the suites

The suites need the setup of `make e2e` (see
[End-to-end tests](dev/testing.md#end-to-end-tests)). They also need
the network: the builder sandboxes pull the kit frontend and the base
images, and the network checks connect to `example.com`. The runtime suite
takes hours. It also needs much free disk space, because seven test kits
build on a large image with Docker Engine.

1. Run the runtime suite:

   ```sh
   make kit-tck
   ```

2. Build the test kits and the example kits, and validate them:

   ```sh
   make kit-tck-validate
   ```

`KIT_TCK_VERSION` selects the version of the suites. The default is
`v3.0.0-m.14`, the version of the specification module in `go.mod`.
Another version needs the network to download the module.
`KIT_TCK_FLAGS` gives the flags of `go test`.

The two targets run the end-to-end test `TestKitTCK` with
`SANDPIT_E2E_KIT_TCK=1`. The test starts a daemon of the end-to-end
harness and runs `scripts/kit-tck.sh` against it. Set
`SANDPIT_E2E_KIT_TCK_OUT` to an absolute folder to keep the reports and
the programs of the run.

You can also run the script against the daemon of your environment:

```sh
scripts/kit-tck.sh -o /tmp/kit-tck runtime
```

The script builds the adapter and `kit-tck` into the output folder, and
writes the JSON report of the runtime suite to `runtime.json` in it.
`scripts/kit-tck.sh drift` compares the pinned version of the
specification module with the latest version.

| Variable | Use |
| --- | --- |
| `KIT_TCK_VERSION` | The version of the suites. |
| `KIT_TCK_TIMEOUT` | The time limit of the runtime suite. The default is `9h`. |
| `KIT_TCK_WAIVERS` | The waiver file. The default is `test/kittck/adapter/waivers.txt`. For a user that is not root and does not have the UID 1000, the default also has the lines of `test/kittck/adapter/waivers-rootless.txt` (see [Waivers](#waivers)). An empty value uses no waivers. |
| `KIT_TCK_KITS` | The test kits of the suite that `validate` builds. The default is `workload egress`. |
| `KIT_TCK_EXAMPLES` | The example kits of the specification that `validate` builds. The default is `claude codex`. An empty value builds no example. |
| `KIT_TCK_UNCLAIMED` | The types that `scripts/kit-tck.sh parts` does not check. The default is `kvm@1`. |
| `SANDPIT_KIT_TCK_CLAIM` | The types that the adapter claims, for example `sbx@1,volume@1`. The adapter turns off all other types. |
| `SANDPIT_KIT_TCK_BASE` | The template of the builder sandbox of `sandpit kit build`. |

The example kits `claude` and `codex` build on images of `dhi.io`, which
needs a login. The builder sandbox pulls these images through the
[registry mirror](templates.md#registry-mirror), which uses the registry
logins of the host. Log in to `dhi.io` first, or set `KIT_TCK_EXAMPLES=`
to validate the test kits only. The daemon of `make kit-tck-validate` has
another home folder, so it does not see a login in `~/.docker`. Set
`DOCKER_CONFIG` to a folder before you log in, and keep it set for
`make kit-tck-validate`. The network policy of the builder sandbox must
also allow `dhi.io`. The `balanced` preset allows it.

### The adapter

The runtime suite runs a program of the runtime, the **adapter**, for each
step of a check. The adapter of Sandpit is in `test/kittck/adapter`. It
does each step with the `sandpit` command, and with the Go SDK where it
must know the reason of an error:

- It makes each sandbox from kits, with no workspace (mountless).
- It builds each test kit of the suite with `sandpit kit build`. In the
  selection records, it puts the kit folder of the suite in place of the
  reference of the build.
- It stores a grant for the kits before each create, so that no approval
  waits for a person.
- It stores the secret of the suite as the global custom secret
  `kit-tck`. It never puts the secret on a command line or in a file.
- It exits with 2 when the daemon refuses a request on purpose, for
  example for a type that Sandpit does not support. It exits with 1 for
  other errors.

The adapter supports only the workspace mode `internal`. It refuses the
modes `host`, `cloned` and `none` with the exit code 2, as the suite
allows.

### Waivers

`test/kittck/adapter/waivers.txt` names the checks that fail for a known
reason, one check on each line. A line that ends with `*` names all checks
that start with the text before it. `make kit-tck` fails for each failed
check that the file does not name. The table gives the reason of each
waiver.

| Check | Reason |
| --- | --- |
| `agent-skills@1/readwrite-granted-when-both-allow`, `agent-skills@1/same-store-at-every-path`, `agent-skills@1/shared-path-widest-mode` | Sandpit mounts the host skill store read-only, also for a kit that asks for `readwrite`. |
| `agent-skill@1/unavailable` | Sandpit skips an optional `agent-skill@1` request with no skills folder when the sandbox starts. The selection record shows the request as selected, not as skipped. |
| `docker-auth@1/*` | The checks send the registry requests of the sandbox to a test registry of the suite, with the `routes` and the `trust` of the binding file. Sandpit has no host route and no extra certificate authority for one sandbox, so the adapter ignores these fields. |
| `SPEC-v3 §7.1.2/exact-version` | The check wants the body of the test kits `exact-context-v2-optional` and `exact-context-v2-required` directly in the profile. These kits are mixins and give no `delivery`, so the body is progressive (`agent-context@2/delivery`): Sandpit writes it to a file of the kit and puts a link to the file in the profile. The check `agent-context@2/delivery` passes. |

A check name can have a space, as in `SPEC-v3 §7.1.2/exact-version`.

A daemon that does not run as root runs the agent with the UID of its
user, so that the files of a workspace keep their owner on the host. Two
checks want the agent user of the kit (UID 1000), so they fail for such a
daemon. `test/kittck/adapter/waivers-rootless.txt` names them.
`scripts/kit-tck.sh` adds this file to the default waivers when it runs as
a user that is not root and does not have the UID 1000. It does not add
the file when you set `KIT_TCK_WAIVERS`.

| Check | Reason with a daemon that does not run as root |
| --- | --- |
| `host-mount@1/agent-writable-root` | `id -u` of the agent gives the UID of the daemon user, not 1000. The specification asks for UID 1000 with a SHOULD. |
| `volume@1/undeclared-retained` | After the kit removes the volume declaration, the agent cannot write to the old folder of the volume ("Permission denied"). The agent has the UID of the daemon user, not 1000. |

Some checks need a feature of the host, and fail when the host does not
have it. These failures are not faults of Sandpit. On such a host, copy
the waiver file, add the checks, and set `KIT_TCK_WAIVERS` to the copy.

| Check | Feature of the host |
| --- | --- |
| `host-port@1/family-honored` | An IPv6 loopback address (`::1`). The check listens on `127.0.0.1` and on `::1`. |
| `network-policy@1/deny-by-default`, `network-policy@2/deny-by-default` | Access to `example.com` and `example.org` on port 443. |
| `network-policy@1/install-phase-scoped`, `network-policy@2/install-phase-scoped` | Access to `example.com` on port 443. |
| `network-policy@2/http-*` | Access to `example.com` and `example.org` on port 443. |

The lines to add for a host with no IPv6:

```text
# This host has no IPv6.
host-port@1/family-honored
```

### Results

The suites ran from 21 to 23 December 2026 with the specification
`v3.0.0-m.14`. The runtime suite ran as root on the gVisor backend, on a
host with 4 shared CPUs and no IPv6. The run used the default waiver file
and the line for a host with no IPv6.

| Run | Result | Time |
| --- | --- | --- |
| `make kit-tck`, all types, before the last corrections | 177 checks: 148 passed, 16 failed, 13 skipped. 12 failures have a waiver. | 5 h 26 min |
| `make kit-tck`, after the corrections, with `SANDPIT_KIT_TCK_CLAIM=agent-skill@1,agent-skills@1,lifecycle@1,agent-context@1,agent-context@2` | 177 checks: 39 passed, 5 failed, 133 skipped. 4 failures have a waiver. The fifth failure is `SPEC-v3 §7.1.2/exact-version`, which now has a waiver. | 2 h 16 min |
| `kit-tck runtime` with one condition of `SPEC-v3 §7.1.2/exact-version` changed, with `SANDPIT_KIT_TCK_CLAIM=agent-context@1,agent-context@2` | 177 checks: 11 passed, 0 failed, 166 skipped. | 1 h 32 min |
| `make kit-tck`, all types, after the corrections | 177 checks: 151 passed, 13 failed, 13 skipped. All 13 failures have a waiver. | 6 h 23 min |
| `make kit-tck-validate`, with `KIT_TCK_EXAMPLES=` | The test kits `workload` and `egress` passed all 19 checks. | 36 min |
| `make kit-tck`, all types, a second time | 177 checks: 151 passed, 13 failed, 13 skipped. All 13 failures have a waiver. | 6 h 31 min |
| `make kit-tck-validate`, with `KIT_TCK_EXAMPLES=`, a second time | The test kits `workload` and `egress` passed all 19 checks. | 31 min |

The suites also ran as a user that is not root (rootless), with
`TestKitTCK` and the waiver file of the repository, the line for a host
with no IPv6, `KIT_TCK_EXAMPLES=` and `KIT_TCK_TIMEOUT=11h`:

| Run | Result | Time |
| --- | --- | --- |
| Runtime suite, rootless, all types | 177 checks: 148 passed, 15 failed, 1 warning, 13 skipped. 13 failures had a waiver. The other two are the checks of `waivers-rootless.txt` (see [Waivers](#waivers)). | 6 h 13 min |
| Validator suite, rootless, with `KIT_TCK_EXAMPLES=` | The test kits `workload` and `egress` passed all 19 checks. | 20 min |

The warning is `resources@1/limit-applied`: the kit asks for a memory
limit of 2 GiB, but a rootless gVisor sandbox on this host has no memory
limit.

The run before the last corrections had 4 failures with no waiver.
The corrections of Sandpit and of the adapter for them are in the same
change:

- `SPEC-v3 §6/env-expanded` and `lifecycle@1/files-written`: the kit grant
  of the adapter failed, because the grant did not give `HOME` to the
  `kit.env` expansion. A grant now expands `kit.env` as a create does.
- `agent-skill@1/existing-conflict`: on gVisor, the guest agent cannot
  read the entries of the image below the mount of the host skill store.
  The daemon now reads them in the root file system of the template.
- `SPEC-v3 §7.1.2/exact-version`: the refusal named the reference that the
  adapter built, not the kit folder of the suite. The adapter now puts the
  kit folder in place of the reference in the text of an error. After
  this correction, the check failed at a later case. That case wants a
  progressive body in the profile, so the check has a waiver (see
  [Waivers](#waivers)).

To test the other cases of `SPEC-v3 §7.1.2/exact-version`, a copy of the
suite also accepted the body in a file of the kit that the profile links
to. With this one change, all cases of the check passed.

The example kits `claude` and `codex` did not build. The builder sandbox
had no login for `dhi.io`, and the `balanced` preset of that version did not
allow `dhi.io` (see [Run the suites](#run-the-suites)).

These checks skip on Sandpit:

| Checks | Why they skip |
| --- | --- |
| `kvm@1/*` (7 checks) | Sandpit does not claim `kvm@1`: a sandbox has no nested KVM. |
| `sbx@1/environment-host`, `sbx@1/environment-cloned`, `sbx@1/environment-none`, `sbx@1/environment-process-none`, `sbx@1/environment-hooks-none` | The adapter supports only the workspace mode `internal` (see [The adapter](#the-adapter)). |
| `host-mount@1/unadvertised-is-unmet` | Sandpit can share host folders, so the check of a runtime that cannot does not apply. |

A run of all types took more than 6 hours on the host of these results.
The default `KIT_TCK_TIMEOUT` is `9h`, and the default `KIT_TCK_FLAGS`
give `go test` the time limit `10h`. On a slower host, set a longer
`KIT_TCK_TIMEOUT`. Also set a longer `-timeout` in `KIT_TCK_FLAGS`, and
keep `-count=1`, for example
`KIT_TCK_TIMEOUT=11h KIT_TCK_FLAGS='-v -count=1 -timeout 12h'`.

### Continuous integration

The workflow `.github/workflows/kits.yml` runs the suites each week, and
on a manual run. Its jobs run only when the repository variable
`SANDPIT_CI_KITS` is `true`.

| Job | What it does |
| --- | --- |
| `kit-tck-runtime` | Runs `make kit-tck` on the gVisor backend in four parts at the same time, and keeps the reports. |
| `kit-tck-parts` | Fails when no part ran a check of a type that Sandpit claims. |
| `kit-tck-validate` | Runs `make kit-tck-validate`. Without the secrets `DHI_USERNAME` and `DHI_TOKEN`, it validates the test kits only. |
| `kit-tck-microvm` | Runs `make kit-tck` on the libkrun backend. It needs a self-hosted Linux runner with `/dev/kvm`, and runs only on a manual run. |
| `kit-spec-drift` | Fails when a newer version of the specification module is available. |

GitHub stops a job on a hosted runner after 6 hours, and a run of all types
took more than 6 hours on the host of the [results](#results). So each part
of the job `kit-tck-runtime` sets `SANDPIT_KIT_TCK_CLAIM` to some of the
types. The job `kit-tck-parts` then runs this command on the reports:

```sh
scripts/kit-tck.sh parts REPORT...
```

The command fails when no report has a result for a check. The variable
`KIT_TCK_UNCLAIMED` names the types that Sandpit does not claim. The
default is `kvm@1`.

## Correct problems

| Problem | What to do |
| --- | --- |
| `kit_approval_required` | Run the command in a terminal, and answer the question. Or inspect the kits with `sandpit kit inspect REF...`, and store a grant with `sandpit kit grant REF...`. |
| `kit_capability_unsupported` | The daemon does not support a required type of the kits. Use other kits. For an optional type, turn it off with `reject_capabilities`. |
| `kit_credential_missing` | A required credential or registry login of the kits has no secret. Set the secret with `sandpit secret set NAME`, or log in to the registry, then start the sandbox again. |
| `kit_invalid` | A kit descriptor or a kit setting is not valid. Read the error, and correct the kit or the kit options. |
| `kit_too_large` | A kit or a composition is larger than a [limit](#limits). Use smaller kits. |
| `sandpit kit build` cannot pull the frontend or an image. | The builder sandbox uses the network policy of the host. Allow Docker Hub and the registries of the images of the kit. For an image that needs a login, for example of `dhi.io`, log in on the host with `docker login dhi.io`. |
| `org_locked` | The organisation policy does not allow the kit or the type. Ask your administrator, or use other kits. |
| The kit state of the sandbox is missing or not valid. | Recreate the sandbox and give its kits with their arguments again. |
| The image of the kits of the sandbox is not on the host. | Recreate the sandbox. |
| A kit step failed. | Read the error: it gives the kit, the phase, the number of the hook and its exit code. To see if the hook started and if it stopped at its time limit, run `sandpit logs NAME --source helper`. To see the output of the hook, run its command with `sandpit exec` in a sandbox without the kit. Correct the kit or its arguments, then start the sandbox again or recreate it. |
