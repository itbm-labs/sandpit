# MCP servers

This page explains how the agents in sandboxes use MCP servers through the
MCP gateway of Sandpit. It tells how to add remote and local servers, how
the gateway keeps the credentials on the host, how the network policy and
the audit records apply, and how to correct problems. It also explains
`sandpit mcp serve`, which gives the tools of Sandpit to an MCP client on
the host.

## How the MCP gateway works

The Model Context Protocol (MCP) lets an agent call the tools of a server.
Sandpit does not give the servers to the sandbox directly. The agent of
each sandbox gets one MCP server entry: the MCP gateway of the daemon.

For each request of an agent, these steps occur:

1. The agent sends the request to `http://mcp.sandpit.internal:8811/mcp`,
   with the token of its sandbox.
2. The gateway checks the token. A token works only in its own sandbox.
3. The gateway selects the server of the tool. It uses only the server
   definitions that are approved and turned on.
4. For a remote server, the gateway connects from the host. The network
   policy of the sandbox applies to the connection. The gateway adds the
   credential of the server on the host.
5. For a local server, the gateway sends the request to the server process
   in a helper sandbox. The server never runs on the host.
6. The gateway removes known credential values from the answer. Then it
   sends the answer to the agent.
7. The gateway writes an audit record for the call.

The sandbox never gets the credential of a remote server. It does not
need a network rule for the server either. The policy log shows each
call.

The gateway serves all servers of the sandbox at `/mcp`. It serves one
server at `/mcp/<server>`, for example
`http://mcp.sandpit.internal:8811/mcp/github`.

## Add a remote MCP server

A remote server has a URL. The URL must use `https`, or `http` with an IP
address.

1. Put the key of the server into a secret. For a key that only one host
   uses, make a custom secret:

   ```console
   $ sandpit secret set-custom search-key --host mcp.example.com
   ```

2. Type or paste the key when the command asks for it. The command does
   not show the key.

3. Add the server:

   ```console
   $ sandpit mcp add search https://mcp.example.com/mcp --auth-secret search-key
   ```

4. Make sure that the server is in the list of a sandbox:

   ```console
   $ sandpit mcp status claude-my-app
   ```

5. List the tools of the server. The sandbox must run:

   ```console
   $ sandpit mcp tools claude-my-app --server search
   ```

The gateway sends the secret in the header `Authorization: Bearer VALUE`
by default. For another header, add `--auth-kind header --auth-header
X-Api-Key`. For HTTP basic authentication, add `--auth-kind
basic-password`. The gateway then sends the secret as the password, with
an empty user name.

For a server with an OAuth login, add `--oauth`, and log in on the host.
See [OAuth logins](#oauth-logins).

A server with the old HTTP transport with server-sent events needs
`--sse`.

## Add a local MCP server

A local server is a program that speaks MCP on its standard input and
output (stdio). Sandpit runs the program in a helper sandbox, never on the
host. The template of the helper sandbox must have the program.

1. Select or build a template that has the program of the server.

2. Put each credential of the server into a secret. The helper sandbox
   finds the secrets of the global scope only.

3. Add the server. Put the command after `--`:

   ```console
   $ sandpit mcp add gh --image ghcr.io/example/github-mcp:1 --secret GITHUB_PERSONAL_ACCESS_TOKEN=github --allow-host api.github.com -- github-mcp-server stdio
   ```

4. Make sure that the server is in the list of a sandbox:

   ```console
   $ sandpit mcp status claude-my-app
   ```

The state is `stopped` until the first request. The gateway makes the
helper sandbox at the first request, so that request can take time. To
connect now, add `--check`.

The gateway first asks the server for its protocol version with the
request `server/discover`. A server that ignores this request gets the
request `initialize` after 4 seconds, on the same process. The gateway
remembers this until the definition changes or the daemon stops.

`--secret VAR=NAME` gives the server the placeholder of the secret NAME in
the variable VAR. The gateway of the helper sandbox writes the real value
into the requests to the hosts of the secret. The server process never
gets the real value.

`--allow-host` adds a host that the helper sandbox can connect to.
`--env NAME=VALUE` gives the server a variable that is not secret.
`--cpus`, `--memory` and `--disk` set the limits of the helper sandbox.

The daemon runs the command with no shell. Give the program and each
argument as separate items.

## Server definitions

A server definition holds the URL or the command of a server, its
credential, its tool filter and its other settings. The daemon keeps the
definitions in `mcp.yaml` in the configuration folder, with mode 0600. The
file holds no secret values: it holds the names of the secrets.

### Scopes

A definition is global, or it is for one sandbox:

- A global definition applies to each sandbox.
- A definition with `--sandbox NAME` applies to the sandbox NAME only.
  In that sandbox, it replaces the global definition with the same name.

A name has 1 to 32 lower-case letters, digits and hyphens. Each scope
holds 64 definitions at most. `sandpit rm` of a sandbox also removes the
definitions of its scope.

To show the definitions that a sandbox can use, run this command:

```console
$ sandpit mcp ls --sandbox claude-my-app
```

### Approval

The gateway uses only an approved definition. These rules apply:

- A definition that you add with `sandpit mcp add` is approved at once.
- A change of `--forward` needs a new approval. Until you approve it, the
  gateway does not use the server.
- A definition from an environment file waits for an approval when it is
  new or changed.

`sandpit mcp approve` shows the definition and asks before it approves.
Examine the URL, the command and the secrets first. An agent can change
an environment file in the workspace.

```console
$ sandpit mcp approve gated --sandbox claude-my-app
```

With `--no-input`, or when stdin is not a terminal, `approve` needs
`--yes`.

### Turn a server on and off

`sandpit mcp disable NAME` turns a definition off. `sandpit mcp enable
NAME` turns it on again. The gateway applies the change at the next
request of a sandbox.

With `--sandbox`, the change applies to one sandbox only. For a global
server, `disable --sandbox` adds a copy of the global definition to the
sandbox, turned off. `enable --sandbox` removes this copy again.

### Servers from environment files

An environment file can define MCP servers in its `mcp` key. See
[MCP servers in environment files](environment-files.md#mcp-servers).
These rules apply:

- `sandpit env up` puts the servers of a sandbox into the scope of that
  sandbox, with the source `env`.
- `env up` never approves a server. It shows a warning with the command
  that approves the server.
- `env up` does not change a server that you added to the sandbox. It
  tells you how to remove your server.
- A plain `sandpit env down` keeps the servers and their approval.
  `env down --rm` and `env up --recreate` remove them.
- `sandpit mcp add --replace`, `mcp enable` and `mcp disable` change the
  source of a server from `env` to `user`. After that, `env down` does
  not remove the server, and `env up` shows a warning.

### Edit the file by hand

The daemon reads `mcp.yaml` at the start, at a reload and at the next
change through the API. After you change the file, reload the daemon:

```console
$ sandpit daemon reload
```

A file that is not valid stops each change until you correct or remove
it. When the file does not open at the start, the daemon has no MCP
gateway. The MCP commands then fail with the error 503 until the daemon
starts again with a good file.

## Agents in the sandbox

The guest agent writes an entry with the name `mcp-gateway` into the
configuration file of the agent at each start of the sandbox:

| Agent | File | Place of the entry |
| --- | --- | --- |
| `claude` | `~/.claude.json` | `mcpServers` |
| `codex` | `~/.codex/config.toml` | `[mcp_servers.mcp-gateway]` |
| `gemini` | `~/.gemini/settings.json` | `mcpServers` |
| `copilot` | `~/.copilot/mcp-config.json` | `mcpServers` |
| `opencode` | `~/.config/opencode/opencode.json` | `mcp` |
| `kiro` | `~/.kiro/settings/mcp.json` | `mcpServers` |
| `antigravity` | `~/.gemini/config/mcp_config.json` | `mcpServers` |
| `cursor` | `~/.cursor/mcp.json` | `mcpServers` |
| `droid` | `~/.factory/mcp.json` | `mcpServers` |
| `goose` | `~/.config/goose/sandpit.json` | `extensions` |
| `grok` | `~/.grok/config.toml` | `[mcp_servers.mcp-gateway]` |
| `pi` | `~/.pi/agent/mcp.json` | `mcpServers` |

The entry has the URL of the gateway and the header `Authorization: Bearer
TOKEN`. The guest agent writes the file with mode 0600. Goose reads its file
with the variable `GOOSE_ADDITIONAL_CONFIG_FILES`, which the command `goose`
of the official template sets. The `shell` agent has no entry. A program in a
shell sandbox reads these variables:

- `MCP_GATEWAY_URL`: the URL of the gateway.
- `MCP_SENTINEL_TOKEN_NAME`: the token of the sandbox.

The guest agent writes no entry for the `docker-agent` agent. The official
template `docker-agent` has the agent file `/etc/docker-agent/sandpit.yaml`
with the entry `mcp-gateway`. The entry reads the two variables when Docker
Agent starts, so the file holds no token. The gateway has a private
address, and Docker Agent does not connect to a private address unless the
entry has `allow_private_ips: true`. An agent file of your own must also
have this field. When the variables are not set,
Docker Agent shows a warning for the entry and continues with its other
tools.

Gemini CLI shows an error for an MCP server that has no tools. So the
`gemini` agent gets the entry only when the gateway has a server for it: a
definition that is approved and enabled. When you add the first server while
the sandbox runs, the sandbox gets the entry at once. Then restart Gemini
CLI in the sandbox, because it reads the file only at its start. The other
agents always have the entry.

The entries of the user in the file stay. Sandpit changes only its own
entry. In `config.toml`, Sandpit changes only the block between
`# BEGIN sandpit (managed)` and `# END sandpit (managed)`.

A sandbox gets no entry and no variables in these cases:

- The sandbox was made with `--no-mcp` (`sandpit create` and `sandpit
  run`).
- The setting `mcp.gateway` is `false`. A change applies at the next start
  of a sandbox.
- The sandbox is a helper sandbox.

The NO_PROXY variable of the guest has `mcp.sandpit.internal`, so a client
connects to the gateway directly.

## Tools and tool names

On `/mcp`, the agent sees the tools of all servers of the sandbox. When two
servers give the same tool name, the gateway gives the name the form
`<server>__<name>`. `--prefix` adds a prefix to each tool name of a
server.

The tool filter of a definition selects the tools that agents can use:

- `--allow-tool PATTERN` allows the tools that match a glob pattern. With
  no `--allow-tool`, all tools are allowed.
- `--deny-tool PATTERN` blocks the tools that match. A deny wins over an
  allow.

A call of a blocked tool gets the JSON-RPC error -32602. The policy log
shows the call with the rule `mcp:tool-denied`.

`sandpit mcp tools SANDBOX` lists the tools that the agent sees. ALLOWED
is `no` for a blocked tool. The command cuts descriptions at 100
characters. Use `--format json` to see the full descriptions. When a
server gives no tools, the command writes its state and its error to
standard error.

The names, the descriptions and the error texts come from the servers.
The commands show them as escaped text, because they are untrusted.

## Credentials

### Keys and tokens of remote servers

`--auth-secret NAME` names a secret: a service or a custom secret. The
gateway reads the value for each request, from the scope of the sandbox
first and then from the global scope. The value must have 8 bytes at
least.

Do not put a credential into `--header` or into the URL. The daemon
refuses header names and URL parameters that look like credentials.

When an answer, an error text or a progress message of a server has the
credential, the gateway replaces the value with `[redacted]`. It also
sends a `credential-misuse` alert, at most once a minute for each server
in each sandbox.

### Secrets in tool arguments

A sandbox can have the placeholder of a secret, for example in a variable.
When a tool argument has a placeholder or a real value of a secret, and
the host of the server is not a host of that secret, the gateway blocks
the call:

- The agent gets the JSON-RPC error -32602.
- The gateway does not send the call to the server.
- The policy log shows a `credential-misuse` record with the rule
  `builtin:credential-misuse`.
- The daemon sends an alert.

After the first 20 such calls of a sandbox in a minute, one summary record
and one alert count the others. See
[Misuse blocks](credentials.md#misuse-blocks).

The server never gets the placeholder or the value.

### OAuth logins

A remote server with `--oauth` uses an OAuth login on the host. The URL of
the server must start with `https://`.

1. Add the server:

   ```console
   $ sandpit mcp add linear https://mcp.linear.app/mcp --oauth
   ```

2. Log in:

   ```console
   $ sandpit mcp login linear
   ```

3. Complete the sign-in in the browser.

The daemon keeps the tokens in the secret store on the host, with the
name `mcp-oauth.<scope>.<name>`. It refreshes them there. A sandbox never
gets the tokens. When the store is a file that is not encrypted, the command
warns you. See [Secret store](credentials.md#secret-store).

The login methods are `browser` and `manual`. The default is `manual` in
an SSH session, on Linux with no display and on a remote host. The
`browser` method does not work on a remote host.

With the `manual` method, `sandpit mcp login` shows the address of the
sign-in page. Open it in a browser and sign in. The browser then goes to
an address on `127.0.0.1` that does not open. Copy the full address from
the address bar of the browser, and paste it at the `Address (no echo):`
prompt. When stdin is not a terminal, the command reads the address from
the first line of stdin.

A login of a definition that is not approved fails: approve the server
first.

When the authorisation server refuses a refresh, the auth state is
`login_expired`. Log in again. When a refresh fails for another reason,
the gateway uses the old token until it expires. It tries the refresh
again after 30 seconds.

`sandpit mcp logout NAME` removes the tokens. The removal of a definition
or of its sandbox also removes the login.

### Rate limits

The setting `credentials.rate_limits` can limit the requests that get the
credential of a server. The key is `mcp:<server>`, for example
`mcp:search`. See [Configuration](configuration.md#keys).

- Each message that the gateway sends to the server (a `POST`) counts for
  `mcp:<server>`. The event stream of the server and the end of a session
  do not count.
- A secret of the sandbox in a tool argument also counts for its own
  limit.
- Over a limit, the gateway does not send the message. The agent gets
  the MCP error `-32003`, and the policy log gets a deny record with the
  rule `builtin:credential-rate-limit`. The server stays ready.

See [Rate limits](credentials.md#rate-limits) in the page about
credentials.

## Network policy

### Remote servers

The gateway connects to a remote server with the network policy of the
sandbox. These rules apply:

- When no rule matches the host and the port of the URL, the gateway
  allows the connection for an approved definition. The policy log shows
  the rule `mcp:<scope>/<name>`, for example `mcp:global/search`.
- A deny rule, the organisation policy, a decision hook and the blocks of
  private addresses win over this allow.
- The HTTP rules of the host apply to the requests of the gateway.
- The gateway refuses redirects, and requests to another scheme, host or
  port than the URL of the definition.

The allow applies to the gateway only. The agent in the sandbox cannot
connect to the host of the server, unless a rule allows it.

A server on your computer or in your private network needs a network rule
for its IP address and its port. `sandpit mcp add` tells you the command:

```sh
sandpit mcp add notes http://127.0.0.1:3000/mcp
sandpit policy allow network 127.0.0.1:3000
```

The gateway connects from the host, so `127.0.0.1` is your computer here,
and not the sandbox.

When `mcp.gateway` is off, a connection to port 8811 is denied with the
rule `builtin:gateway`.

### Local servers

A helper sandbox has its own network policy. The sandbox rules of the
parent sandbox do not apply to it. The global rules and the rules of its
template apply. `--allow-host` adds hosts to the rules of the helper.

## Helper sandboxes

The gateway makes a helper sandbox for a local server at the first
request of a sandbox. These rules apply:

- The name is `<parent>-mcp-<server>`. A name that is too long is cut and
  gets `-` and 6 hexadecimal digits.
- A helper has the labels `sandpit.mcp.parent` and `sandpit.mcp.server`.
- A helper is mountless. It uses the `shell` agent, and it has no MCP
  gateway.
- The image is the `--image` of the definition, or the setting
  `templates.base_image`. The default is the base template `docker`, which has
  Node.js and Python with uv. A helper never starts a Docker Engine.
- The limits are those of the definition, else `mcp.helper.resources`,
  else `resources`.
- A helper stops when its parent stops. It also stops when it gets no
  request for `mcp.helper.idle_timeout` (10 minutes by default).
- A helper goes when its parent goes.
- A changed definition gives a new helper at the next request.

`sandpit ls` does not show helpers. `sandpit ls -a` shows them, with the
AGENT `MCP helper`. `sandpit inspect` of a helper has the row `MCP
helper:`.

A server that fails 5 times in 10 minutes gets the state `failed`. The
wait between two starts is 1 second at first, and it doubles up to 60
seconds.

## Sessions, notifications and forwarding

A client in the sandbox can open an MCP session with the gateway. A
session gives these features:

- The gateway sends the `list_changed` notifications of tools, prompts
  and resources to the client.
- The gateway asks the client for its roots (`roots/list`), and gives the
  paths to the servers as they are.
- The gateway sends the sampling and elicitation requests of a server to
  the client, but only for the requests that `--forward` lists.

A client gets the requests of a server outside a call only when it opens
the stream of the session (an HTTP GET).

### Forward sampling and elicitation

With sampling, a server uses the model of the agent. With elicitation, a
server asks the user a question. Both send data from the server to the
agent, so they are off by default.

To turn them on, add `--forward`:

```console
$ sandpit mcp add docs https://mcp.example.com/mcp --forward sampling,elicitation --replace
```

A change of `--forward` needs a new approval. Without `--forward`, the
server gets the error "method not found".

The gateway removes `includeContext` and `_meta` from a forwarded request,
so the client adds no context of other servers. The audit record has the
method, the server and the decision. It never has the body.

### Limits of sessions

- A sandbox has 16 sessions at most. When the gateway cannot remove an
  unused session, a new client works with no session. Such a client gets
  no notifications, roots, sampling or elicitation.
- A session ends after 30 idle minutes, at a DELETE request, or when the
  sandbox stops. An unknown session ID gets the error 404.
- A request with no session ID works with no session.
- A session can forward 10 requests a minute, with 4 in progress at most.
  A further request gets the error -32000. A forwarded request has 1 MiB
  at most.
- A forwarded request has the time limit `mcp.call_timeout`, or the
  timeout of the server when that is longer.
- A local server gets one process for each session, with 4 processes at
  most. A further session gets the error 503 on `/mcp/<server>`. On
  `/mcp`, it uses the shared process of the requests with no session, with
  no session features for that server.
- A client with the protocol version 2026-07-28 gets a session through
  `initialize`.

## Status and audit

### Status of the servers

`sandpit mcp status SANDBOX` shows the gateway of a sandbox and the state
of each server:

| State | Meaning |
| --- | --- |
| `ready` | The gateway is connected to the server. |
| `starting` | The gateway connects to the server, or starts its helper sandbox. |
| `stopped` | The gateway has no connection yet. It connects at the next request. |
| `failed` | The server stopped with an error. ERROR tells why. |
| `needs_approval` | The definition waits for `sandpit mcp approve`. |
| `needs_login` | The server needs `sandpit mcp login`. |
| `denied` | The network policy denies the server. |
| `disabled` | The definition is off. |

When no agent uses the gateway, `sandpit mcp tools` connects to the
servers for a short time only. The state is then `stopped` again, and
LAST RESULT shows the last known state and its time. TOOLS and ERROR are
of that time too. In the JSON, the field `last_result` has these values.
The daemon forgets them when the sandbox stops, when the definition
changes and when the daemon stops.

To connect to each server now, use `--check`. The sandbox must run:

```console
$ sandpit mcp status claude-my-app --check
```

`sandpit inspect` has the row `MCP gateway:` with the state of each
server. `sandpit system info` has the row `MCP gateway:` with the setting
`mcp.gateway` and the number of definitions.

### Records of the policy log

The gateway writes one record for each `tools/call`, `prompts/get` and
`resources/read`, and for each forwarded request. A record has these
values:

- The path type `mcp` and the kind `mcp-call`.
- The host and the port of the URL. For a local server, the host is
  `stdio:<helper>`.
- The server, as `<scope>/<name>`, the method and, for `tools/call`, the
  tool.
- The decision and the rule.

The TOOL column of `sandpit policy log` shows `SCOPE/NAME:TOOL`. These are
the rules of the records:

| Rule | Meaning |
| --- | --- |
| `mcp:<scope>/<name>` | The gateway sent the call to the server. |
| `mcp:tool-denied` | The tool filter of the definition blocked the call. |
| `mcp:not-approved` | The definition waits for an approval. |
| `builtin:credential-misuse` | The call had a secret for another host. The gateway did not send the call. |
| `builtin:credential-rate-limit` | A credential of the call is over its rate limit. The gateway did not send the call. The agent gets the MCP error `-32003`. |

A record never has the arguments, the result or a header value of a call.
The records of refused calls have limits for each sandbox. See
[Many records](network-policy.md#many-records).

The OCSF export has the MCP calls too. See
[OCSF export](network-policy.md#ocsf-export). The event sinks get an
`mcp.server` event when the state of a server changes, and the `alert`
events. See [Event sinks](event-sinks.md).

## Limits

| Limit | Value |
| --- | --- |
| Time of one call | `mcp.call_timeout` (60 seconds by default, 1 second to 10 minutes), or `--timeout` of the server (1 hour at most). A late answer gets the error -32001. |
| Result of one call | `mcp.max_result` (4 MiB by default, 32 MiB at most). |
| Request of the agent | 4 MiB. |
| Requests in progress in one sandbox | 32. A further request gets the error -32000. |
| Items of one server | 512 tools, prompts, resources or resource templates, and 8 MiB of each list. |
| Items of one sandbox | 2048 of each kind, and 16 MiB of each list. |
| Tool name | 128 letters, digits, `_`, `.` and `-`, with the prefix. |
| Tool schema and description | 64 KiB and 8 KiB. |
| Answer of a remote server | 64 MiB, and 8 MiB for each server-sent event. |
| Definitions | 64 in each scope. |

The gateway drops the items that break a limit. `sandpit mcp status` shows
a warning for each reason.

## Serve sandbox tools to an MCP client

`sandpit mcp serve` is different from the gateway. It is an MCP server
on the host. An MCP client on the host, for example an orchestrator
agent, uses its tools to make sandboxes and to give work to the agents in
them.

### Use stdin and stdout

Most clients start a local server as a command. For example:

```console
$ claude mcp add sandpit -- sandpit mcp serve --root ~/src/my-app
```

A client that reads a JSON file has an entry like this one:

```json
{
  "mcpServers": {
    "sandpit": {
      "command": "sandpit",
      "args": ["mcp", "serve", "--root", "/home/me/src/my-app"]
    }
  }
}
```

The server stops when the client closes stdin, or at SIGINT or SIGTERM.

Each message is one line. For a line that is not JSON, the server answers
with the JSON-RPC error -32700 and the ID `null`, and goes on. It writes
one warning to stderr. After 20 such lines in a row, the server stops.

### Use HTTP

1. Start the server on a loopback address:

   ```console
   $ sandpit mcp serve --http 127.0.0.1:8765
   ```

2. Copy the bearer token from stderr. The server writes it one time.

3. Give the client the URL `http://127.0.0.1:8765/mcp` and the header
   `Authorization: Bearer TOKEN`.

The server refuses a request with no token or a bad token (401). It
refuses a request from a web page of another origin (403). With
`--token-file`, the bearer token is the token in the file.

### Tokens and tools

When you give no API token, the server makes a temporary token with the
name `mcp-serve-<8 hex>`:

- The token has the `run` scope, or the `read` scope with `--read-only`.
- The daemon keeps the token in memory only. It expires after 24 hours.
  The server makes a new token after 12 hours.
- When the daemon refuses the token, for example after a restart of the
  daemon, the server makes a new token at once. Then it sends the request
  again.
- The server revokes its tokens when it stops.

The scope of the token selects the tools. A `read` token gives 6 tools
that only read. A `run` or `admin` token gives all tools. `--tools`
limits the tools more. No tool can change the policy or the secrets.

`sandbox_create` takes only a template from a registry, not a host path.
It gives each new sandbox the label `sandpit.mcp.created=1`. A sandbox can
use a host folder as its workspace only when the folder is in a `--root`
folder.

Command output, file content and other data from a sandbox are untrusted.
An agent in a sandbox can write text that tries to give instructions to
the MCP client.

See [`sandpit mcp serve`](cli.md#sandpit-mcp-serve) for all options.

## The desktop app

The desktop app shows the MCP servers too:

- The **MCP servers** tab of the **Secrets** screen adds, approves and
  removes definitions, and starts OAuth logins. See
  [MCP servers](desktop.md#mcp-servers).
- The **Settings** tab of a sandbox shows the servers of the sandbox and
  their tools. See
  [MCP servers in a sandbox](desktop.md#mcp-servers-in-a-sandbox).
- The **Network** tab of a sandbox shows the MCP call and MCP connection
  records.

The app shows MCP texts only as plain text. It never gets an OAuth token
or a header value of an MCP server.

## Correct problems

| Problem | Cause | What to do |
| --- | --- | --- |
| The agent has no `mcp-gateway` entry. | The sandbox has `--no-mcp`, `mcp.gateway` is off, or the configuration file of the agent was not valid at the start. | Examine `sandpit mcp status SANDBOX`. Correct the configuration file, and restart the sandbox. |
| The agent gets HTTP 401 from the gateway. | The token is missing, or it is the token of another sandbox. | Use the variable `MCP_SENTINEL_TOKEN_NAME` of the same sandbox. |
| The agent gets HTTP 403 on `/mcp/<server>`. | The definition waits for an approval. | Run `sandpit mcp approve NAME`. |
| The agent gets HTTP 404 on `/mcp/<server>`. | The server is unknown, disabled or for another agent. | Run `sandpit mcp ls --sandbox SANDBOX`. |
| The state is `denied`. | A deny rule or the organisation policy denies the host, or the URL has a private address. | Run `sandpit policy log --summary --decision deny`. It gives the command that allows the server. |
| The state is `needs_login`. | The server needs an OAuth login, or it refused the OAuth token. | Run `sandpit mcp login NAME`. |
| The state is `failed` for a remote server. | The server refused the secret (HTTP 401), or it gave an error. | Examine ERROR. Set the secret again. |
| The state is `failed` for a local server. | The program is not in the image, or it stops. | Examine ERROR. Use an image with the program. |
| ERROR tells that the server did not answer the request `initialize`. | The program does not speak MCP on its standard input and output, or it starts too slowly. | Run the program in a sandbox with `sandpit exec`. Examine its output. |
| The state is `stopped`, and you do not know why the server gives no tools. | The gateway has no connection now. | Run `sandpit mcp status SANDBOX --check`. |
| A tool call gets the error -32602. | The tool filter blocks the tool, or the arguments have a secret for another host. | Examine `sandpit policy log`. |
| The agent does not see a new tool. | The agent keeps its old list of tools. | Ask the agent to list the tools again, or start a new session. |
| The MCP commands fail with 503. | `mcp.yaml` did not open at the start of the daemon. | Correct or remove the file. Then restart the daemon. |
