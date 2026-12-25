# Environment files

This page explains environment files (`sandpit.yaml`). An environment file
lists the sandboxes of a project and the MCP servers of their agents.
`sandpit env up` makes and starts the sandboxes, and `sandpit env down`
stops them. The page tells how to write the file, how Sandpit finds it,
why it asks before it applies a file, what it changes in a sandbox that
exists, and the limits.

## What an environment file does

An environment file describes each sandbox of a project: the agent, the
workspace, the template, the network rules, the published ports, the
secrets, the MCP servers and the commands that prepare the sandbox. Put the
file in the folder of the project, and add it to version control. Each
person in the team can then make the same sandboxes with one command.

The file cannot do these things:

- It cannot run a command on the host. The file has no key for a host
  command, and the CLI refuses each key that it does not know, for example
  `hooks` or `lifecycle`.
- It cannot hold a secret value. The file names secrets. `sandpit env up`
  asks for the values in the terminal and sends them only to the daemon.
- It cannot give a real credential to the guest through an environment
  variable. See [Secrets](#secrets).
- It cannot approve an MCP server. You approve each MCP server of the file
  with `sandpit mcp approve`. See [MCP servers](#mcp-servers).

## Write a file and start the sandboxes

1. Go to the folder of the project:

   ```console
   $ cd ~/src/my-app
   ```

2. Write `sandpit.yaml`. `sandpit init` writes a first file with comments:
   it looks at the languages, the package managers, the compose file and the
   `devcontainer.json` file of the project. It does not open the network: the
   hosts of the package managers are comments. For Go, PHP, Ruby, Java and
   Rust, it selects the [base template](templates.md#base-templates) `full`,
   because the default template does not have these languages. For pnpm, Yarn,
   Bun and Poetry, a setup line installs the package manager first. Then
   change the file:

   ```yaml
   # yaml-language-server: $schema=https://raw.githubusercontent.com/itbm-labs/sandpit/main/internal/envfile/sandpit.schema.json
   version: 1
   sandboxes:
     web:
       agent: claude
       ports: ["8080:3000"]
       network:
         allow: [registry.npmjs.org]
       setup:
         - npm ci
   ```

3. Examine the plan. The command changes nothing:

   ```console
   $ sandpit env up --dry-run
   ```

4. Make and start the sandboxes. The command shows the plan again and asks
   you to accept it:

   ```console
   $ sandpit env up
   Plan for /home/me/src/my-app/sandpit.yaml (you did not accept this file before):

   web: create a sandbox
     - create a sandbox for the agent claude in /home/me/src/my-app
     ! add the env rule: allow network "registry.npmjs.org"
     - publish the port 127.0.0.1:8080 -> 3000/tcp
     - run once in the guest: "npm ci"

   A line that starts with ! widens what a sandbox can do. Examine these lines.
   Apply this plan, and trust this version of the file? [y/N] y
   web: Creating the sandbox
   web: Adding the env rule: allow network "registry.npmjs.org"
   web: Publishing the port 127.0.0.1:8080 -> 3000/tcp
   web: Starting sandbox claude-my-app
   web: Running setup line 1 of 1
   ...
   web: Starting the agent
   KEY   NAME            STATE     ACTION
   web   claude-my-app   running   created
   ```

5. Attach to the agent:

   ```console
   $ sandpit attach claude-my-app
   ```

6. At the end of the day, stop the sandboxes:

   ```console
   $ sandpit env down
   ```

## How the CLI finds the file

With no `-f FILE`, the CLI looks for `sandpit.yaml` in the current folder,
then in each parent folder. The search stops at the first of these
folders:

- a folder that has `.git` (a file or a folder), so that the search stays
  in one Git work tree;
- your home folder;
- the root folder.

Give another file with `-f FILE`. A relative `FILE` starts at the current
folder. The file must be a regular file of at most 256 KiB.

Relative paths in the file start at the folder of the file. A path that
starts with `~/` starts at your home folder.

## Your own values in sandpit.local.yaml

`sandpit.yaml` is for the team. Put your own values, for example another
host port or more memory, in `sandpit.local.yaml` in the same folder. The
file is optional. Do not add it to version control:

```console
$ echo sandpit.local.yaml >> .gitignore
```

The local file has the same keys as `sandpit.yaml`, but it needs only the
values that are different. It does not need `version`:

```yaml
sandboxes:
  web:
    resources: {memory: 16GiB}
    ports: ["18080:3000"]
    env: {EDITOR: vim}
```

`sandpit env up` and `sandpit env down` merge the two files with these
rules:

| Value | What the merge does |
| --- | --- |
| A text, a number, `true` or `false` | The value of the local file replaces the value of `sandpit.yaml`. |
| A map, for example `env`, `resources` or an entry of `sandboxes` | The merge goes key by key. A new key is added. So the local file can also have an entry that `sandpit.yaml` does not have. |
| A list, for example `network.allow`, `shadows` or `setup` | The items of the local file come after the items of `sandpit.yaml`. An equal item is not added again. |
| `ports` | A port of the local file replaces a port with the same guest port. It replaces a range only when it has all guest ports of the range. |
| `mounts` | A mount of the local file replaces the mount with the same `target`. |
| `agent_args`, `ssh_agent.keys` and `mcp` of an entry | The list of the local file replaces the list. |
| `mcp.servers` | The merge finds a server by its `name`, and goes key by key. A list of the server in the local file replaces the list. |
| A key with no value | It changes nothing. To give an empty text, write `""`. |
| A value with the tag `!override` | The value replaces the value of `sandpit.yaml` in full, also a map or a list. |

- To remove an item of a list or a key of a map, replace the list or the map:
  `ports: !override ["9090:3000"]`, or `shadows: !override []` for an empty
  list.
- Relative paths start at the folder of the files.
- The CLI checks the merged values. An error names the file with the bad
  value.
- The trust and the plan are for the merged values. So `env up` also asks
  after a change of the local file. The plan names the local file.
- For another file, the local file has `.local` before the extension:
  `team.local.yaml` for `-f team.yaml`.
- The local file can use the [arguments](#arguments) of the file, and give
  other default values: `args: {region: eu}`.
- With `--no-local`, the CLI ignores the local file.
- When Git tracks the local file, `env up` shows a warning. Then remove the
  file from Git with `git rm --cached sandpit.local.yaml`. The file stays on
  your disk.

An agent in direct mode can write `sandpit.local.yaml` too, also when the
file did not exist. Examine the plan before you accept it.

## The keys of the file

The file is YAML. It has these keys at the top:

| Key | Value |
| --- | --- |
| `version` | Must be `1`. |
| `args` | Optional. The arguments of the file. See [Arguments](#arguments). |
| `sandboxes` | The entries: 1 to 16. Each entry is one sandbox. |
| `mcp` | Optional. The MCP servers of the agents. See [MCP servers](#mcp-servers). |

The key of an entry has 1 to 31 lower-case letters, digits and hyphens,
and starts with a letter or a digit. Use the key with `env up KEY` and
`env down KEY`.

The CLI reads the file strictly. These are errors: an unknown key, a key
that occurs two times, a YAML alias or anchor, a value of the wrong type,
and a second YAML document. Each error names the file, the line, the
column and the field:

```text
Error: /home/me/src/my-app/sandpit.yaml:12:7: sandboxes.web.ports[0]: bad port ...
```

An editor with the YAML language server can complete the keys and show
errors. Put the comment line `# yaml-language-server: $schema=...` of the
example above at the start of the file. `sandpit env schema` prints the JSON
schema, for example for a computer with no network.

### Arguments

The key `args` declares arguments. A value under `sandboxes` or `mcp` uses
one with `${args.NAME}`:

```yaml
version: 1
args:
  node: "22"
  region: {description: The region of the test server}
sandboxes:
  web:
    agent: claude
    env: {REGION: "${args.region}"}
    setup: ["nvm install ${args.node}"]
```

Give a value with `--arg`. An argument with no default value needs one:

```console
$ sandpit env up --arg region=eu --arg node=24
```

- The value goes into one text of the file, so it can never add a key.
- `$${args.NAME}` gives the text `${args.NAME}`. All other text with `$`
  stays, for example `${HOME}` in a setup line.
- The file cannot read an environment variable of the host, because it can
  have a secret. To use one, give it yourself:
  `--arg region="$REGION"`. Do not give a secret as an argument: use
  [secrets](#secrets).
- A new value changes the file for the trust question.

`env down`, `env exec` and `env logs` need no values.

### Keys of an entry

| Key | Value | Default |
| --- | --- | --- |
| `agent` | The agent, for example `claude` or `codex`. | The key of the entry. |
| `name` | The sandbox name. | The daemon selects it: `<agent>-<folder>`. |
| `workspace` | The workspace folder. | `.`, the folder of the file. |
| `mode` | `direct`, `clone`, `mountless` or `review`. See [Workspaces](workspaces.md). | `direct` |
| `template` | The template, for example `my-tools:1`. | The template of the agent. |
| `devcontainer` | `true`, or the path of a `devcontainer.json` file of the workspace. See [Dev containers](devcontainers.md). Not with `template`. | `false` |
| `backend` | `auto`, `gvisor`, `libkrun`, `vz`, `microvm`, `openvmm` or the name of a [driver plug-in](plugins.md). | The backend setting of the daemon. |
| `resources` | `cpus` (0 to 1024), `memory` and `disk` (sizes such as `8GiB`). | The defaults of the daemon. |
| `mounts` | Extra folders: a list of `{source, target, read_only}`. `source` is a host path. `target` is an absolute guest path. `~/` at its start is the home folder of the sandbox. | None. |
| `shadows` | Workspace paths that get a folder or a file on the sandbox disk, for example `node_modules` or `.env:file`, or a pattern such as `".env*"`. See [Shadow folders](workspaces.md#shadow-folders). Not in clone mode. | None. |
| `caches` | [Package caches](package-caches.md) that the sandbox shares with the other sandboxes of the project: `npm`, `pip`, `uv`, `go`, `cargo`, `maven` or `gradle`. Not in mountless mode. Read [the risk](package-caches.md#the-risk) first. | None. |
| `env` | Environment variables of the agent, as a map. | None. |
| `agent_args` | Arguments of the agent, as a list. | None. |
| `kits` | The [kits](kits.md) of the sandbox. See [Kits of an entry](#kits-of-an-entry). | None. |
| `reject_capabilities` | Optional capability types of the kits to turn off, for example `[clipboard@1]`. Needs `kits`. | None. |
| `ports` | Published ports, with the syntax of `sandpit port publish`. TCP only. See [Ports](#ports). | None. |
| `network` | Network rules of the sandbox. See [Network rules](#network-rules). | None. |
| `secrets` | Secrets of the sandbox. See [Secrets](#secrets). | None. |
| `ssh_agent` | SSH agent forwarding: `{enabled, keys, confirm}`. | No forwarding. |
| `display` | A virtual screen: `true` for 1280x800, or a size such as `1920x1080`. See [The display of a sandbox](display.md). | No display. |
| `model` | The model server of the agent: `{provider, name, base_url, context_window}`. See [Model server](#model-server). | Your setting `agent_models`. |
| `ask` | `true` keeps the permission prompts of the agent. See [Permission prompts](agents.md#permission-prompts). | Your setting `agent_ask`. |
| `setup` | Shell lines that run one time in the guest, after the create. See [Setup lines](#setup-lines). | None. |
| `mcp` | The names of the MCP servers of the file that the sandbox gets, for example `[github]`. `[]` gives none. See [MCP servers](#mcp-servers). | All MCP servers of the file. |

Other rules:

- A mountless entry has no workspace. When it gives one, `env up` shows a
  warning and ignores it.
- A review entry can have only read-only mounts.
- Two entries cannot have the same name.
- When two entries have the same agent, workspace and mode, each one must
  have a name.

### Kits of an entry

`kits` adds kits to the agent of the entry, in the order of the list. An
item is a reference, or a mapping with `ref` and `args`:

```yaml
sandboxes:
  web:
    agent: claude
    kits:
      - ghcr.io/acme/tools-kit:2
      - ref: ./kits/lint
        args: {level: strict}
```

- A kit folder starts with `./`, `../`, `~/` or `/`. `env up` builds it
  before the create, as `--kit ./kits/lint` does. A relative path starts at
  the folder of the file.
- A kit in a Git repository needs a full commit, for example
  `https://github.com/acme/kits#ref=COMMIT&path=lint`. `env up` builds it
  before the create. When you change the commit, `env up` finds the
  difference. See [Kits in a Git repository](kits.md#kits-in-a-git-repository).
- `oci-layout:PATH[:TAG]` names an OCI layout.
- To make a sandbox from a workload kit, put the workload kit first, and
  give no `template`. See
  [Make a sandbox from kits](kits.md#make-a-sandbox-from-kits).
- Do not write a secret in `args`.

`env up` shows each kit in the plan. The trust question covers the text of
the file, not the content of a kit. For the content, `env up` asks a second
question in a terminal: it shows the permissions of the kits that no grant
covers. `--yes` does not answer this question. With no terminal, store a grant
first with `sandpit kit grant`. See
[Permissions](kits.md#permissions-grants-and-approvals).

### Ports

Each item of `ports` is a [port spec](ports.md#port-specs), as for `sandpit
port publish` and for `-p` of `sandpit run`:

```yaml
ports:
  - "8080:3000"                # 127.0.0.1:8080 to the guest port 3000
  - "8000-8002:3000-3002"      # three ports
  - "9229"                     # a free host port for the guest port 9229
```

- Put each spec in quotes. Some YAML tools read `8080:30` with no quotes as
  a number.
- For a guest port with no host port, the daemon selects a
  [free host port](ports.md#free-host-ports). `env up` shows the port that
  the daemon selected, and the next `env up` keeps it.
- An entry has at most 32 ports. Each port of a range counts.
- When you change or remove a port in the file, the next `env up` removes the
  old port. It removes only a port that an earlier `env up` published. A port
  that you published with `sandpit port publish` stays.
- A port on an address that is not a loopback address is a
  [sensitive item](#sensitive-items).

### Network rules

The `network` key has five lists:

```yaml
network:
  allow: ["api.stripe.com:443", "*.npmjs.org"]
  groups: [playwright]
  github_repos: ["octo-org/octo-app", "octo-org/octo-docs:ro"]
  deny: ["telemetry.example.com"]
  http:
    - hosts: [api.github.com]
      methods: [GET]
      paths: ["/repos/me/**"]
    - decision: deny
      hosts: [uploads.example.com]
```

- `allow` and `deny` are host patterns, as for `sandpit policy allow
  network`. Each pattern becomes one network rule. `allow` cannot have
  `localhost`, because this name is the sandbox itself. For a service on
  the host, use `host.sandpit.internal:PORT`.
- `groups` are the names of [groups of hosts](network-policy.md#groups-of-hosts)
  that the sandbox can connect to. `sandpit policy groups` lists them. Each
  name becomes one group rule. A daemon with an earlier version has no
  groups, and `env up` then stops with an error.
- `github_repos` are the only repositories on GitHub that the sandbox can
  use, each as `OWNER/NAME`. With `:ro` at the end, the sandbox cannot push.
  Each repository becomes some HTTP rules and one network rule. See
  [One repository on GitHub](network-policy.md#one-repository-on-github). The
  word `origin` does not work here, because an agent can change the Git remote
  of the workspace.
- Each `http` item becomes one HTTP rule. `decision` is `allow` (the
  default) or `deny`. `methods` are HTTP methods in upper case, or `ANY`.
  Each path starts with `/`. A path has no spaces, `?`, `#`, empty
  segments, `.` or `..`, and has `**` only as a full segment.
- One entry cannot allow and deny the same host. Two HTTP rules with the
  same hosts cannot have other decisions.

These rules are policy rules with the source `env` and the scope of the
sandbox. They apply to that sandbox only. `sandpit policy ls --sandbox
NAME` shows them. See [Network policy](network-policy.md) for the order of
the rules.

`env up` removes each `env` rule of the sandbox that the file does not
have, and adds the missing rules. It never changes a rule that you added
with `sandpit policy`. When one of your rules has the other decision for
the same hosts in the same scope, the daemon refuses the `env` rule:

```text
Error: web: policy rule conflict: rule r-... already denies network access to the same hosts in the same scope; remove that rule first
```

Remove your rule, or change the file. Then run `env up` again.

The daemon keeps rules that mean the same as one rule, for example
`example.com` and `Example.COM.`. `env up` adds such a rule one time.

### Secrets

The file never holds a secret value. The `secrets` key has two parts:

```yaml
secrets:
  require: [anthropic, github]
  custom:
    stripe: {host: api.stripe.com, env: [STRIPE_API_KEY], prefix: sk_test_}
```

- `require` names secrets that must exist, in the global scope or in the
  scope of the sandbox. Set them first with `sandpit secret set`. When a
  required secret does not exist, `env up` does not change that sandbox.
- `custom` defines custom secrets in the scope of the sandbox. `host` is
  the host that gets the value, with an optional `:port`. For more than one
  host, use the list `hosts`. A host can start with `*.` or `**.`. `in`
  lists the places of a request where the value goes: `header`, `query` and
  `body`. The default is `[header]`. `env` lists the guest variables that
  get the placeholder. With no `env`, the variable is the name in upper
  case, with `_` for each `-` and `.`. `prefix` is the start of the
  placeholder. See [Credentials](credentials.md#custom-secrets).

`env up` asks for the value of each custom secret that is new, that
changed, or that has no value. It asks with no echo, before it creates or
recreates a sandbox. So when you give no answer, no sandbox is made and no
sandbox is removed. A value must have at least 8 bytes. The value goes
only to the daemon. `env up` never shows it and never writes it to a file.

`env up` refuses an `env` variable that is a guest variable of a
credential service (`sandpit services`) or of a custom secret, with "Use
secrets: instead". Such a variable gets a placeholder in the guest. A
real value in the file would reach the guest.

`env up` never removes a secret. The daemon removes the secrets of the
scope of a sandbox when it removes the sandbox.

### Model server

```yaml
model:
  provider: ollama
  name: MODEL
```

The agent uses this model server in the place of its own model service.
`provider` is `ollama`, `lmstudio`, `llamacpp`, `vllm`,
`openai-compatible`, `anthropic-compatible` or `openrouter`. `none` means
the model service of the agent, also when your settings have a model
server for the agent.

`name` is the name of the model. Without it, the sandbox uses the only
model of the server. `base_url` is the URL of the server, and
`context_window` is the context window of the model in tokens. For these
keys, see [Local models](local-models.md).

The file goes to all persons of the project, but `localhost` is the
computer of each person. Before the create, `env up` checks that the
server runs and has the model.

### SSH agent forwarding

```yaml
ssh_agent:
  enabled: true
  keys: ["SHA256:AbC..."]
  confirm: true
```

`enabled` is `true` by default. `keys` selects the keys that the sandbox
can use: a SHA256 fingerprint, the path of a public key file or the
comment of a key. It needs at least one key. `confirm` asks for an
approval before each signature, and is `true` by default. See
[Credentials](credentials.md).

Give the SHA256 fingerprint of a key, not the path of a key file in the
folder of the project. An agent can change a file in the workspace.

### MCP servers

The `mcp` key at the top of the file defines MCP servers for the agents.
It has the form of the `mcp` key of an sbxenv file: each item of
`servers` has a `name`, and a `url` or a `command` with `args`.

```yaml
version: 1
mcp:
  servers:
    - name: linear
      url: https://mcp.linear.app/mcp
      auth: {oauth: true}
    - name: fetch
      command: uvx
      args: [mcp-server-fetch]
      network:
        allow: [api.github.com]
      secrets: {GITHUB_TOKEN: github}
sandboxes:
  web:
    agent: claude
    mcp: [linear, fetch]
  db:
    agent: codex
    mode: mountless
    mcp: []
```

A server with a `url` is a remote server. The gateway connects to it from
the host. A server with a `command` is a local server. It runs in a helper
sandbox, never on the host. These are the keys of a server:

| Key | Value |
| --- | --- |
| `name` | 1 to 32 lower-case letters, digits and hyphens. It starts with a letter or a digit. Each server of the file has another name. |
| `url` | The URL of a remote server: `https`, or `http` to an IP address. Give no credential in the URL. |
| `transport` | `http` (the default for a `url`) or `sse`. A server with a `command` has `stdio`. |
| `headers` | Headers of a remote server that are not secret, as a map. Give no credential here. |
| `auth` | The credential of a remote server: `secret` (the name of a secret), `kind` (`bearer`, the default, `header` or `basic-password`) and `header`. Or `oauth: true`, with `client_id` and `scopes`, for an OAuth login with `sandpit mcp login`. |
| `command`, `args` | The program of a local server and its arguments. The helper sandbox runs them with no shell. |
| `image` | The template of the helper sandbox. |
| `env` | Environment variables of a local server that are not secret, as a map. |
| `secrets` | Environment variables of a local server that get a secret, as a map from the variable to the name of the secret. |
| `network` | `allow`: the hosts that the helper sandbox can connect to. |
| `resources` | `cpus`, `memory` and `disk` of the helper sandbox. |
| `tools` | `allow` and `deny`: patterns of the tool names that the agents can use. `deny` wins. |
| `tool_prefix` | A prefix that the gateway adds to each tool name. |
| `timeout` | The time limit of one tool call, from `1s` to `1h` in whole seconds, for example `10m`. |
| `agents` | The agents that get the server. With no `agents`, all agents get it. |
| `forward` | The requests from the server that the gateway sends to the agent: `sampling` and `elicitation`. |

The `mcp` key of an entry selects the servers of the sandbox. With no
`mcp` key, the sandbox gets all servers of the file. With `mcp: []`, it
gets none. Each name must be a server of the file.

`env up` puts each server of an entry as an MCP server definition with the
source `env` in the scope of the sandbox. The definition applies to that
sandbox only. `sandpit mcp ls --sandbox NAME` shows it.

The daemon does not approve a definition from a file, also when you
accepted the plan. An agent can change the file, so you examine each
server and approve it yourself. `env up` shows a warning for each server
that waits:

```text
Warning: web: the MCP server linear waits for an approval. Check it and approve it with: sandpit mcp approve linear --sandbox claude-my-app
```

The gateway does not use the server until you approve it. A definition
keeps its approval while the file does not change the server. When the
file changes the server, the definition waits for a new approval.

`env up` removes each definition with the source `env` of the sandbox that
the file does not have. It never changes a definition that you added with
`sandpit mcp add`. When the sandbox already has such a definition with the
name of a server of the file, `env up` keeps your definition and shows a
warning. To use the server of the file, remove your definition with
`sandpit mcp rm NAME --sandbox SANDBOX` and run `env up` again.

The file holds no secret value. `auth.secret` and `secrets` name secrets
that you set with `sandpit secret set`. When such a secret does not exist,
`env up` shows a warning. The plan shows only the scheme and the host of
the URL of a remote server, never its path, its query or the values of
its headers.

### Setup lines

The setup lines prepare a new sandbox, for example `npm ci`. `env up`
runs them with `sh -c` in the guest, as the agent user, in the work
folder, one after the other. They run after `env up` created the sandbox.
A line that ran does not run again after a stop, a start or a change of the
file.

The first line that fails stops the setup, and `env up` exits with code
1. The message has the number and the start of the line, as it is in the
file. It does not have the value of an [argument](#arguments). With
`devcontainer`, the commands of `devcontainer.json` run first, and the message
tells when such a command failed. The sandbox stays. Correct the line, and run
`env up` again. It continues with the line that failed. Ctrl-C stops the line that runs, and the next
`env up` runs it again. When you changed a line that ran before, `env up`
runs all lines again.

When you change the lines after a complete setup, `env up` shows a warning
and runs nothing. To run all setup lines again, use `--setup`:

```console
$ sandpit env up --setup web
```

`sandpit recreate` makes the root disk of a sandbox with kits again, but it
keeps the labels. So `env up` does not run the setup lines after it. Use
`--setup` then too. After `sandpit recreate --kit`, `env up` compares the
references of the kits with the file, but not their arguments.

The label `io.sandpit.env.setup` of the sandbox keeps how many lines ran. A
daemon of an older version cannot change a label. Then the setup does not run
again after a failure: remove the sandbox (`sandpit rm -f NAME`) and run
`env up` again.

When a step before the setup fails, for example a network rule or the
start, `env up` removes the new sandbox again. So the next `env up` runs
the setup. When you press Ctrl-C during the create, `env up` cancels the
create, and the daemon removes the new sandbox. A daemon of an older version
continues the create. Then `env up` waits for the end of the create, for at
most 5 minutes, and removes the new sandbox.

The output of the setup lines comes from the guest. The CLI writes it to
stderr, and escapes the control characters in it.

## Trust and the plan

An agent in a sandbox in direct mode can change the files of the
workspace, also `sandpit.yaml` and `sandpit.local.yaml`. A changed file
can, for example, allow a new host or forward your SSH agent. So `env up`
shows the plan and asks before it applies a file that is new, or that
changed after you accepted it. Examine the plan before you accept it. The
plan shows all parts of each entry: also the template, the limits, the
mounts, the variables, the arguments of the agent and the setup lines.

Only one `env up` works on a file at a time. A second one waits until the
first one ends.

The trust store `<config>/env-trust.json` keeps a digest for each file
that you accepted (see [Configuration](configuration.md)):

```json
{"version":1,"files":{"/home/me/src/my-app/sandpit.yaml":{"sha256":"sha256:...","trusted_at":"2026-12-13T10:00:00Z"}}}
```

- The digest is of the decoded file, with the values of
  `sandpit.local.yaml`, and of the real host paths (after symbolic
  links) of the workspaces and the mount sources. A change of a comment or
  of the layout does not ask again. A changed symbolic link asks again.
- When a real path changes after the plan, `env up` refuses to create the
  sandbox: "make the plan again and examine it".
- The daemon reads the symbolic links again when it creates the sandbox.
  So after the create, `env up` compares the host folders of the new
  sandbox with the real paths of the plan. When they are not the same,
  `env up` removes the new sandbox and stops with the same message.
- The store has mode 0600 in a folder with mode 0700. Each change replaces
  it atomically. It keeps at most 1024 files, and removes the oldest.
- When the store is not valid, is larger than 4 MiB, or other users can
  write it, `env up` trusts no file. Correct or remove the store. Then
  accept each file again.

### Sensitive items

A line of the plan that starts with `!` widens what a sandbox can do.
These are the sensitive items:

- a workspace or a mount source outside the folder of the file;
- a template that is not a base template, and the image of a dev container;
- a variable that can send the traffic of a program to another server, or
  that can make a program run other code, for example `ANTHROPIC_BASE_URL`,
  `HTTPS_PROXY`, `PATH` or `NODE_OPTIONS`;
- a variable whose name is the one of a secret. The plan does not show its
  value;
- each network rule;
- each required secret and each custom secret;
- SSH agent forwarding, also with `confirm: false`;
- an SSH key file in the folder of the file;
- a published port on an address that is not a loopback address;
- `backend: gvisor`, which isolates the sandbox less strongly than a
  microVM;
- a model server, because it gets the prompts and the code;
- `provider: none` in `model`, because your setting `agent_models` can give
  a local model;
- `ask: false`, because your setting `agent_ask` can be `true`;
- each MCP server of the entry: the host of a remote server, or the
  command and the template of a local server, with the secrets, the hosts
  and the forwarded requests.

### Questions, --yes and --no-input

| Case | What `env up` does |
| --- | --- |
| The file is new or changed, in a terminal | Shows the plan and asks. The answer `y` applies the plan and trusts the file. |
| The file is new or changed, with `--yes` | Shows the plan, applies it and trusts the file. |
| The file is new or changed, with `--no-input` or with no terminal, and no `--yes` | Shows the plan on stderr and stops with exit code 125: "run: sandpit env up --yes". It changes nothing. |
| The file is trusted | Applies the file and does not show the plan. |
| `--dry-run` | Shows the plan and the trust state, and changes nothing. With `--format json`, the plan is JSON. |
| A custom secret needs a value, with no terminal | Stops for that entry with exit code 125 and names the secret. `--yes` does not give secret values. |

`sandpit env down` does not ask about trust. It asks one time before
`--rm` removes the sandboxes, unless you give `--yes`.

## How env up finds a sandbox

`env up` gives each new sandbox these labels:

| Label | Value |
| --- | --- |
| `io.sandpit.env.file` | The absolute path of the file. |
| `io.sandpit.env.key` | The key of the entry. |
| `io.sandpit.env.vars` | The version of `env`: 4 hex digits of its digest. |
| `io.sandpit.env.kit-args` | The version of the `args` of the `kits`: 4 hex digits of their digest, for an entry with kits. |
| `io.sandpit.env.setup` | How many setup lines ran, for an entry with setup lines. |
| `io.sandpit.env.ports` | The published ports that `env up` published: 8 hex digits of a digest for each port, or `none`. The word `partial` comes first when the sandbox also has ports from before the first record. |

`sandpit inspect --format json NAME` shows them. `env up` and `env down`
find each sandbox by these labels first. A sandbox that has no labels is
found by the name of the entry, or by its workspace, agent and mode. Then
`env up` shows a warning: recreate the sandbox to add them. A sandbox with the labels of another entry or of
another file is never used.

## What env up changes in a sandbox that exists

For a sandbox that exists, `env up` does these steps:

1. It defines each custom secret that is new, that changed, or that has
   no value.
2. It removes the `env` rules that the file does not have, and adds the
   missing ones.
3. It removes a published port that overlaps a port of the file, and a port
   that an earlier `env up` published and that the file does not have now. It
   publishes the missing ports. It also tries again to open a port of the file
   with the state [`failed`](ports.md). It keeps the other ports. A sandbox of
   an earlier version has no record of the ports of `env up`. There, `env up`
   keeps the old port. When the file has a new host port for the same guest
   port, a warning shows the command that removes the old one.
4. It removes the MCP server definitions with the source `env` that the
   file does not have, and puts each server that is new or that changed.
   See [MCP servers](#mcp-servers).
5. It starts the sandbox when it is stopped.
6. It runs the setup lines that did not run yet, when the last setup did
   not complete. See [Setup lines](#setup-lines).
7. It starts the agent when it does not run.

### Drift and --recreate

Some fields are fixed when the daemon makes the sandbox. When such a
field of the file is not the same in the sandbox, it is drift. `env up`
shows a warning for each one, and changes nothing else for it:

```text
Warning: web: drift: shadows is none in the sandbox, and node_modules in the file. Recreate the sandbox to change it
```

These fields can drift: `name` (for a sandbox found by its labels),
`agent`, `mode`, `workspace`, `template`, `kits`, `kits.args`,
`devcontainer`, `backend`, `env`, `resources.cpus`, `resources.memory`,
`resources.disk`, `mounts`, `shadows`, `caches`, `agent_args`,
`ssh_agent.enabled`, `ssh_agent.keys`, `ssh_agent.confirm`, `display`,
`model` and `ask`. The backend `microvm`
matches each microVM backend, and `auto` matches all backends. Extra mounts
of the sandbox are not drift. `model` and `ask` drift only when the file has
the key. For a pattern in `shadows`, `env up` compares only the paths that the
sandbox has. It does not look for new files that match the pattern.

The API does not show `env` and the `args` of the kits. `env up` compares
their versions in the labels `io.sandpit.env.vars` and
`io.sandpit.env.kit-args`, so the warning about a change of them names no
variable, no argument and no value. A sandbox of an earlier version has no
such label, so there `env up` does not find the change. The prefix of a custom
secret is not compared. The places of a custom secret are compared only when the file has
`in`. For `kits`, `env up` compares the references, but not the content of a kit
folder. Recreate the sandbox to apply such a change.

With `--recreate`, `env up` asks for each sandbox with drift. Then it
removes the sandbox and creates it again, and runs the setup lines. The
disk of the old sandbox, its checkpoints and the changes in it are lost. The MCP servers of
the file are defined again, and they wait for a new approval. `--yes`
answers the question.

```console
$ sandpit env up --recreate
```

## Work in a sandbox of the file

`sandpit env exec` and `sandpit env logs` take the key of an entry in place
of the name of its sandbox:

```console
$ sandpit env exec web -- npm test
$ sandpit env exec -it web -- bash
$ sandpit env logs web --follow
```

They are [`sandpit exec` and `sandpit logs`](cli.md) with the same options.
In `env logs`, `-f` is `--follow`, so give another file with `--file FILE`.

## Stop and remove the sandboxes

`sandpit env down` stops the sandboxes of the file:

```console
$ sandpit env down
KEY   NAME            STATE     ACTION
web   claude-my-app   stopped   stopped
```

A stop keeps the MCP server definitions of the sandboxes and their
approval.

With `--rm`, it removes the sandboxes, their disks and their checkpoints,
after one question for all of them. The question names the sandboxes with
checkpoints that you made. It also removes the MCP server definitions with the
source `env` of each sandbox. The daemon also removes the `env` rules, the
secrets and the MCP server definitions of the scope of each sandbox. A
sandbox that does not exist is not an error: its action is `missing`.

```console
$ sandpit env down --rm
Remove the sandboxes claude-my-app and their disks? The changes in them are lost. [y/N] y
```

## The output

The output has one row for each entry:

| Column | Value |
| --- | --- |
| `KEY` | The key of the entry. |
| `NAME` | The sandbox name. |
| `STATE` | The state of the sandbox at the end, for example `running`. |
| `ACTION` | `created`, `recreated`, `updated` (rules, ports, secrets or MCP servers changed), `started`, `unchanged`, `stopped`, `removed`, `missing` or `failed`. |

The progress, the warnings, the questions and the output of the setup
lines go to stderr. With `--format json`, stdout has one JSON object:

```json
{
  "file": "/home/me/src/my-app/sandpit.yaml",
  "items": [
    {"key": "web", "name": "claude-my-app", "state": "running", "action": "created", "setup": 1}
  ]
}
```

An item can also have `warnings`, `mcp_approval` (the MCP servers of the
sandbox that wait for an approval), and `error` when the work for the
entry stopped. With `--quiet`, the output has only the sandbox names.

When one entry fails, `env up` continues with the next entry. At the end
it shows the table and the errors. The hint of an error comes directly after
it.

| Exit code | Meaning |
| --- | --- |
| 0 | All entries are done. |
| 1 | A setup line failed, or you answered no. |
| 125 | A Sandpit error: the file is not valid, the file needs your answer and the CLI cannot ask, or the daemon refused a step. |
| 130 | You pressed Ctrl-C. |

## Limits

| Item | Limit |
| --- | --- |
| Size of the file, and of the local file | 256 KiB each |
| YAML nesting | 32 levels |
| Entries, with the entries of the local file | 16 |
| Setup lines of an entry | 16, each at most 4 KiB. The commands of a dev container count too. |
| Arguments of the file | 32 |
| Network rules of an entry (`allow`, `deny` and `http` together) | 256 |
| `env` variables of an entry | 64 |
| Agent arguments of an entry | 64 |
| Mounts of an entry | 32 |
| Shadows of an entry | 32 |
| Ports of an entry | 32 |
| Required secrets, and custom secrets, of an entry | 32 each |
| SSH keys of an entry | 16 |
| MCP servers of the file, and names in the `mcp` key of an entry | 32 each |
| Arguments of an MCP server | 63 |
| Value of a custom secret | At least 8 bytes |

A value in the file must not have control characters, bidi controls or
line separators, so that a value cannot hide a part of the plan in a
terminal. A setup line and an agent argument can have tabs.

## Examples

[examples/web-project](../examples/web-project/README.md) is a complete
project with an environment file. It has a published port, a database and a
secret.

A web project with a database client in a second sandbox:

```yaml
version: 1
sandboxes:
  web:
    agent: claude
    name: web-dev
    template: my-tools:1
    resources: {cpus: 4, memory: 8GiB}
    shadows: [node_modules, ".env*"]
    env: {NODE_ENV: development}
    ports: ["8080:3000", "127.0.0.1:9229:9229"]
    network:
      allow: ["registry.npmjs.org", "api.stripe.com:443"]
      http:
        - {hosts: [api.github.com], methods: [GET], paths: ["/repos/me/**"]}
    secrets:
      require: [anthropic]
      custom:
        stripe: {host: api.stripe.com, env: [STRIPE_API_KEY], prefix: sk_test_}
    setup:
      - npm ci
    mcp: [github]
  db:
    agent: codex
    name: db-tools
    mode: mountless
    mounts:
      - {source: ../schemas, target: /work/schemas, read_only: true}
    mcp: []
mcp:
  servers:
    - name: github
      url: https://api.githubcopilot.com/mcp/
      auth: {secret: github}
      tools:
        deny: ["delete_*"]
```

Start only one entry of a file in another folder:

```console
$ sandpit env up web -f ~/src/my-app/sandpit.yaml
```

Start the sandboxes in a script. The script must not ask, so accept the
plan with `--yes`:

```console
$ sandpit env up --yes --no-input --format json
```

A script cannot give the value of a custom secret. For a new sandbox,
`env up` asks for the value of each custom secret. So run the first
`env up` of an entry with custom secrets in a terminal.

## Correct problems

| Problem | What to do |
| --- | --- |
| `no sandpit.yaml found` | Go to the folder of the project, write the file with `sandpit init`, or give the file with `-f FILE`. The search stops at `.git` and at your home folder. |
| `env up must ask before it applies the environment file` | Examine the plan on stderr. Then run `sandpit env up --yes`, or run `env up` in a terminal. |
| `the custom secret NAME of the entry KEY needs a value` | Run `env up` in a terminal, so that it can ask for the value. |
| `the required secrets NAME do not exist` | Set the secret with `sandpit secret set NAME`. |
| `... is a guest variable of ...; Use secrets: instead` | Remove the variable from `env`, and use `secrets:`. |
| `policy rule conflict` | Remove your rule with the other decision (`sandpit policy rm ID`), or change the file. |
| `the MCP server NAME waits for an approval` | Examine the server with `sandpit mcp inspect NAME --sandbox SANDBOX`. Then approve it with `sandpit mcp approve NAME --sandbox SANDBOX`. |
| `the file has no MCP server NAME in mcp.servers` | Add the server to `mcp.servers`, or remove the name from the `mcp` key of the entry. |
| `sandbox SANDBOX already has the MCP server NAME, which did not come from an environment file` | Remove your definition with `sandpit mcp rm NAME --sandbox SANDBOX`, and run `env up` again. Or keep your definition. |
| `the MCP server NAME uses the secret SECRET, which does not exist` | Set the secret with `sandpit secret set SECRET`. |
| `setup line N exited with code C (LINE)` | Correct the line, and run `env up` again. It continues with this line. |
| `the devcontainer.json command N (KEY) exited with code C` | Correct the command in `devcontainer.json`, and run `env up` again. It continues with this command. |
| `the setup lines changed after they ran` | Run them again with `sandpit env up --setup KEY`. |
| `there is no agent NAME` | Correct `agent`. `sandpit agent ls` lists the agents. |
| `the argument NAME has no value` | Give it with `--arg NAME=VALUE`, or put a default value in `args`. |
| `sandbox NAME belongs to the entry KEY of FILE` | Give the entry another name. |
| `more than one sandbox has the labels of this entry` | Remove the extra sandboxes. |
| `cannot read the trust store` | Correct or remove `<config>/env-trust.json`. Then accept each file again. |
