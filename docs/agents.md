# Agents

An agent adapter tells Sandpit how to run a coding agent: the template, the
start command, the credential services and the network hosts. This page
gives the built-in agents, tells how to add
[an agent of your own](#your-own-agents), and gives what is special for each
built-in agent.

## The built-in agents

| Agent | Program | Vendor | Licence | How the agent gets its model |
| --- | --- | --- | --- | --- |
| `claude` | Claude Code | Anthropic | Not open source | An Anthropic API key, a Claude account or Amazon Bedrock |
| `codex` | Codex CLI | OpenAI | Apache-2.0 | An OpenAI API key or a ChatGPT account |
| `gemini` | Gemini CLI | Google | Apache-2.0 | A paid Gemini API key, or a Google account with a Gemini Code Assist Standard or Enterprise licence |
| `antigravity` | Antigravity CLI | Google | Not open source | A Google account, or a Gemini API key |
| `copilot` | GitHub Copilot CLI | GitHub | Not open source | A GitHub token with the "Copilot Requests" permission |
| `cursor` | Cursor CLI | Cursor | Not open source | A Cursor API key |
| `droid` | Factory Droid | Factory | Not open source | A Factory API key |
| `goose` | Goose | Agentic AI Foundation | Apache-2.0 | An API key of a model provider |
| `grok` | Grok Build | xAI | Not open source | An xAI API key |
| `kiro` | Kiro CLI | AWS | Not open source | A Kiro API key |
| `opencode` | OpenCode | Anomaly | MIT | An API key of a model provider |
| `pi` | Pi | Earendil Works | MIT | An API key of a model provider |
| `docker-agent` | Docker Agent | Docker | Apache-2.0 | An API key of a model provider |
| `shell` | A login shell with no agent | - | - | - |

The model providers are Anthropic, OpenAI, Google, OpenRouter, Groq,
Mistral, xAI and Amazon Bedrock. See
[Built-in services](credentials.md#built-in-services). Some agents can also
use a model on your computer, for example with Ollama. See
[Local models](local-models.md).

To start an agent, set its secret and run it in your project:

```console
$ sandpit secret set anthropic
$ sandpit run pi
```

- The real secret stays on the host. The sandbox gets a placeholder, and
  the gateway writes the real value into the requests to the hosts of the
  service.
- Each agent runs its tools with no approval prompts, because the sandbox
  is the isolation boundary. To keep the prompts, see
  [Permission prompts](#permission-prompts).
- Sandpit does not publish an image with an agent. The first use of an
  agent downloads the program from its vendor and builds the template on
  your computer. See
  [Agent templates on first use](templates.md#agent-templates-on-first-use).
- Each Sandpit version pins one version of each agent, and turns off the
  auto-updater of the agent. The Dockerfile of the template has the version
  and the checksums, for example `templates/pi/Dockerfile`.
- The sandbox allows the hosts of the agent in all policy presets. See
  [Agent rules](network-policy.md#agent-rules). The telemetry hosts of the
  vendors are not in these rules.

### Permission prompts

An agent asks before it changes a file or runs a command. In a sandbox,
Sandpit turns these questions off. To keep them for one sandbox, use
`--ask`:

```console
$ sandpit run claude --ask
```

To keep them in each new sandbox of an agent, add `agent_ask` to
`settings.yaml`. The key `"*"` is for each agent that has no entry of its
own:

```yaml
agent_ask:
  codex: true
```

`--ask=false` turns the questions off for one sandbox.

| Agent | With `--ask` |
| --- | --- |
| `claude`, `copilot`, `cursor`, `droid`, `gemini`, `antigravity`, `grok`, `kiro`, `docker-agent` | The agent starts with no permission flag, so it uses its own default. |
| `codex` | Codex also uses its own sandbox in the sandbox. It asks before a command that needs the network, or that writes outside the workspace. |
| `opencode` | The agent reads files with no question. It asks before each other tool. |
| `goose` | Goose starts in the mode `approve`. |
| `pi`, `shell` | They have no permission prompts, so `--ask` is an error. |

Notes:

- The questions do not replace the sandbox or the
  [network policy](network-policy.md). They let you follow and stop the work
  of the agent.
- To change `--ask` for a sandbox that exists, stop the sandbox first. Then
  run `sandpit run` with `--ask` or `--ask=false`.
- `--ask` changes only the agent session. A command that
  [runs one prompt](#run-one-prompt) has no terminal, so nobody can answer.
  It keeps the permission flags.
- An [environment file](environment-files.md) has the key `ask`.

### Run one prompt

To run an agent for one prompt with no terminal, use `sandpit exec` in a
running sandbox. The command prints the answer and ends:

| Agent | Command in the sandbox |
| --- | --- |
| `antigravity` | `agy --dangerously-skip-permissions -p "PROMPT"` |
| `cursor` | `cursor-agent --force --trust --approve-mcps -p "PROMPT"` |
| `droid` | `droid exec --skip-permissions-unsafe "PROMPT"` |
| `goose` | `goose run -t "PROMPT"` |
| `grok` | `grok --always-approve -p "PROMPT"` |
| `pi` | `pi --approve -p "PROMPT"` |

For example:

```console
$ sandpit exec pi-my-app -- pi --approve -p "Explain this repository"
```

The tool `agent_run` of `sandpit mcp serve` uses the same commands. See
[The MCP server of Sandpit](mcp.md).

### Continue a session

The sessions of an agent stay on the disk of its sandbox until you remove
the sandbox. `sandpit run` attaches to the agent when it still runs. When
the agent has ended, `sandpit run` starts it again with a new session. To
continue an old session, start the agent with `sandpit exec -it`:

| Agent | Continue the last session | Select a session |
| --- | --- | --- |
| `antigravity` | `agy --dangerously-skip-permissions --continue` | `agy --dangerously-skip-permissions --conversation ID` |
| `cursor` | `cursor-agent --force --trust --approve-mcps --continue` | `cursor-agent --force --trust --approve-mcps --resume` |
| `droid` | `droid --auto high --resume --last` | `droid --auto high --resume` |
| `goose` | `goose session --resume` | `goose session --resume --session-id ID` |
| `grok` | `grok --always-approve --continue` | `grok --always-approve --resume ID` |
| `pi` | `pi --approve --continue` | `pi --approve --resume` |

For example:

```console
$ sandpit exec -it pi-my-app -- pi --approve --continue
```

## Your own agents

An agent file adds an agent of your own. It is one YAML file, and you write
no Go code. The file tells how to install and start the agent, and which
credentials and hosts the agent needs. An agent file can also change a
built-in agent.

This file adds a command-line agent from npm:

```yaml
version: 1
name: my-agent
description: The agent of my team
build:
  install:
    - npm install --global my-agent@1.2.3
command: [my-agent]
permission_flags: [--no-prompts]
prompt: [my-agent, --print, "{prompt}"]
services: [anthropic]
hosts: ["api.anthropic.com:443"]
```

1. Add the file:

   ```console
   $ sandpit agent add ./my-agent.yaml
   ```

2. Go to the folder of your project, and start the agent:

   ```console
   $ sandpit run my-agent
   ```

The CLI, the terminal dashboard, the desktop app, the API and the SDKs show
your agents together with the built-in agents.

| Command | What it does |
| --- | --- |
| `sandpit agent ls` | Lists the agents. SOURCE tells which agents have an agent file. |
| `sandpit agent show NAME` | Shows the commands, the template, the credentials and the hosts of an agent. With `--yaml`, it prints the agent file. |
| `sandpit agent add SOURCE` | Adds an agent from a file, an `https://` address, or kits. |
| `sandpit agent rm NAME` | Removes the agent file. A built-in agent is then as before. |

The folder [examples/agents](../examples/agents/README.md) has two complete
files: a new agent (Aider), and an agent that extends a built-in agent. The
[JSON schema](schemas/agent.schema.json) gives completion and checks in your
editor.

### The keys of an agent file

Only `version` and `name` are necessary. An agent also needs a base:
`image`, `build`, `kits` or `extends`.

| Key | Value |
| --- | --- |
| `version` | The version of the file format: `1`. |
| `name` | The name of the agent for `sandpit run`: 1 to 32 lower-case letters, digits and single hyphens. The name of a built-in agent changes that agent. |
| `description` | One line about the agent. |
| `extends` | A built-in agent. It gives each value that the file does not set. |
| `image` | The template of the sandbox: an image reference, `oci-layout:/path` or `docker-archive:/path.tar`. |
| `build` | How the daemon makes the template. See [Install the agent](#install-the-agent). |
| `kits` | The kits of the agent, with the workload kit first. See [An agent from kits](#an-agent-from-kits). |
| `command` | The start command, as a list. The item `{permission_flags}` is the place of the permission flags. Without it, the flags go to the end. |
| `permission_flags` | The flags that let the agent work with no question. With `--ask`, the start command does not have them. |
| `prompt` | The command that runs the agent for one task and ends, as a list. The item `{prompt}` is the task. The tool `agent_run` of [`sandpit mcp serve`](mcp.md#serve-sandbox-tools-to-an-mcp-client) uses this command. |
| `resume` | The arguments after the start command that open the last conversation. `sandpit agent show` prints them. |
| `env` | Environment variables of the sandbox. |
| `services` | The [credential services](credentials.md#built-in-services) of the agent. |
| `hosts` | The hosts that the sandbox can reach in all policy presets. See [Host patterns](network-policy.md#host-patterns). |
| `files` | Text files in the home folder of the agent. See [Files and workspace trust](#files-and-workspace-trust). |
| `workspace_trust` | The file that tells the agent that you trust the workspace. |
| `model` | How the agent uses the model server of `--provider`. See [A model server for your own agent](#a-model-server-for-your-own-agent). |
| `state` | The paths with the sessions and the logins of the agent, for example `~/.my-agent`. A [saved template](templates.md#save-a-sandbox-as-a-template) leaves them out. |
| `mcp` | The file in which the agent reads its MCP servers. `path` is the file, `key` is the key of the servers, for example `mcpServers`, `url_key` is the key of the URL (default: `url`), and `type` is the value of the key `type`. Sandpit then adds the [MCP gateway](mcp.md) to the file. |

The CLI and the daemon check the file. An error gives the line and the
column:

```console
$ sandpit agent add ./my-agent.yaml
Error: the agent file ./my-agent.yaml is not valid:
  ./my-agent.yaml:10:12: services[0]: unknown credential service "antropic": use one of anthropic, ...
```

### Install the agent

With `build`, the daemon makes the template on your computer. It makes the
template one time, before the first sandbox of the agent.

| Key | Value |
| --- | --- |
| `build.install` | The shell lines, in their order. A line runs with `sh -ec` as root. To run a line as the user of the agent, write `{run: "LINE", user: agent}`. |
| `build.base` | The base image. The default is the template of the built-in agent in `extends`. Without `extends`, it is the [base template](templates.md#contents-of-the-base-template), which has Node.js, Python, `uv` and Git. |
| `build.hosts` | Hosts that only the build can reach. |

- The lines run in a sandbox of their own. That sandbox has no workspace, no
  credentials and no MCP gateway. It can reach `build.hosts` and the hosts
  that your network policy allows. Sandpit removes it at the end.
- The first command that fails stops the build. The error shows the last
  lines of the output, and it gives the path of the log. The log is
  `agent-builds/NAME.log` in the [state folder](configuration.md#files-and-folders).
- Install the programs for all users, for example in `/usr/local`. In a
  sandbox of a root user, the agent does not use the home folder
  `/home/agent`.
- Write a fixed version in each line, for example `my-agent@1.2.3`. The
  daemon makes the template again only when a line or the base image
  changes. It then removes the old template when no sandbox uses it.

With `image`, you give a template that has the agent. To make one, see
[Make a custom template](templates.md#make-a-custom-template).

The [labels](templates.md#labels) of an image in `image` or `build.base` do
not change the agent. The agent gets only the commands, the credentials and
the hosts that `sandpit agent show` prints.

### Change a built-in agent

Give the file the name of the built-in agent, and write only the values that
you want to change. For example, this file changes the permission flags of
Codex and adds a host:

```yaml
version: 1
name: codex
permission_flags: [--sandbox, danger-full-access, --ask-for-approval, on-request]
hosts: ["{builtin}", "registry.example.com:443"]
```

- A value of the file replaces the built-in value.
- `env` and `state` add to the built-in values.
- In `services` and `hosts`, the item `{builtin}` stands for the built-in
  values. Without it, the agent gets only the values of the file.

To keep the built-in agent and add a variant, use another name with
`extends`. See
[claude-review.yaml](../examples/agents/claude-review.yaml).

`image` in the file wins over the key `agents` of
[settings.yaml](configuration.md#keys). `--template` of `sandpit run` wins
over both.

### Files and workspace trust

An agent can ask questions at its first start, for example if you trust the
folder. To answer them, give the settings files of the agent:

```yaml
files:
  - path: ~/.my-agent/settings.json
    text: |
      {"theme": "dark", "telemetry": false}
workspace_trust:
  path: ~/.my-agent/trust.json
  text: |
    {"trusted": ["{workspace}"]}
```

- A path starts with `~/`, the home folder of the agent in the sandbox.
- In `text`, `{workspace}` and `{home}` stand for the paths in the sandbox.
- Sandpit does not change a file that exists. With `overwrite: true`, it
  writes the file at each start of the sandbox.
- `mode` gives the permission bits, for example `"0644"`. The default is
  `"0600"`.

### Credentials of your own agent

Do not write a password or an API key in an agent file, and do not put one
in the arguments of a kit. The file is not a secret, and `sandpit agent show`
prints it. Sandpit refuses a value in `env` that looks like the key of a
credential service.

- For a [built-in service](credentials.md#built-in-services), write its name
  in `services`, and set the key with `sandpit secret set`. The gateway puts
  the real key into the requests to the hosts of the service.
- For another service, make a
  [custom secret](credentials.md#custom-secrets) with
  `sandpit secret set-custom`. Write the host in `hosts`.

### A model server for your own agent

With the key `model`, your agent can use a [local model](local-models.md).
Give the API that the agent speaks, and the environment variables that it
reads:

```yaml
model:
  api: openai-chat
  env:
    OPENAI_BASE_URL: "{base_url}"
    OPENAI_API_KEY: "{api_key}"
    MY_AGENT_MODEL: "{model}"
```

- `api` is `openai-chat` (`/chat/completions`), `openai-responses`
  (`/responses`) or `anthropic` (`/v1/messages`). Sandpit refuses a server
  that does not have the API.
- `{base_url}`, `{model}`, `{api_key}` and `{context_window}` get the values
  of the server. One variable must have `{base_url}`, and one variable must
  have `{model}`. For an OpenAI API, `{base_url}` ends with `/v1`.
- Sandpit gives the variables only to a sandbox that has a model server.

Then run the agent with the options:

```console
$ sandpit run my-agent --provider ollama --model MODEL
```

### An agent from kits

When the agent has a [kit](kits.md), give the reference of the kit. Sandpit
makes the agent file for you:

```console
$ sandpit agent add ghcr.io/acme/agent-kit:1 --name acme
```

The command shows the permissions of the kit, and asks. It then stores a
[grant](kits.md#permissions-grants-and-approvals), so that `sandpit run acme` does not ask
again. In an agent file, `kits` does not work together with `command`,
`permission_flags`, `prompt`, `resume`, `files`, `workspace_trust`, `state` or
`mcp`, because the kits give these values.

### An agent file from the internet

An agent file cannot run a command on your computer. But it gives an agent
hosts and credentials. A bad file can thus send your code to a server, or use
your API key for other work.

`sandpit agent add` shows the commands, the credentials and the hosts of the
file. For a file from an `https://` address or from the standard input, it
also shows the content of each file in `files` and in `workspace_trust`, and
the keys `mcp`, `state` and `model`. It then asks before the daemon keeps the
file. Before you answer:

- Check each host in `Hosts`. The agent can send data to these hosts.
- Check that the agent needs each credential.
- Check the install lines. They run in a sandbox, but the program that they
  install gets your code.
- Check the content of the files. A settings file can have a command that the
  agent runs at each start, for example a hook.

`--yes` accepts the file with no question. In a script, also give the digest
that the command showed when you checked the file. Sandpit then refuses a file
that changed after your check:

```console
$ sandpit agent add https://example.com/my-agent.yaml --yes --digest sha256:DIGEST
```

The daemon can read an image from a path of your computer (`oci-layout:` or
`docker-archive:`). Sandpit refuses such a path in a file from an address or
from the standard input. If you trust the file, save it, and then add it from
your computer.

### Where Sandpit keeps the files

The daemon keeps the file as `agents/NAME.yaml` in its
[config folder](configuration.md#files-and-folders). `sandpit agent show NAME`
prints the path. You can edit the file there. A change applies to the next
new sandbox.

A sandbox keeps the values that it was made with. When the file changed after
that, `sandpit run` tells you so. To use the new values, remove the sandbox,
and start the agent again:

```console
$ sandpit rm my-agent-my-project
$ sandpit run my-agent
```

When you [move a sandbox](remote.md#move-a-sandbox-to-another-host) to another computer,
add the agent file there first. This is also necessary for a file that
changes a built-in agent.

## Antigravity

The Antigravity CLI (`agy`) is the follower of Gemini CLI for personal
Google accounts. Google AI Pro, Google AI Ultra and the free plan work with
this agent, and not with Gemini CLI.

```console
$ sandpit run antigravity
```

There are two ways to log in:

- **A Google account.** The CLI shows a login URL at its first start. Open
  the URL in the browser of the host, log in, and paste the code into the
  terminal. This login stays in the sandbox: the file
  `~/.gemini/antigravity-cli/antigravity-oauth-token` has the real tokens,
  and each program in the sandbox can read it. Sandpit cannot keep these
  tokens on the host. A new sandbox needs a new login.
- **A Gemini API key.** Set the key with `sandpit secret set google`. The
  sandbox gets only a placeholder. The CLI then shows no login page.

Notes:

- An OAuth login of `sandpit secret login google` is for Gemini CLI. The
  Antigravity CLI cannot use it. A sandbox of this agent does not get the
  login, and `sandpit run` shows a warning.
- The first start asks for the colours. Then it asks if Google can collect
  and use your interactions. Sandpit does not answer these questions for you.
- A login with an account of an organisation (`agy login`) needs more hosts.
  Add them for the sandbox:

  ```console
  $ sandpit policy allow network www.googleapis.com:443 businessaicode.googleapis.com:443 --sandbox NAME
  ```

- `sandpit template save` leaves the login and the conversations out of the
  template.

## Cursor

```console
$ sandpit secret set cursor
$ sandpit run cursor
```

Make a user API key in the Cursor dashboard, under **Integrations**. Cursor
CLI exchanges the key for session tokens at each start. The sandbox never gets
the key or a real token: the gateway makes the exchange and gives the
sandbox sealed copies of the tokens. See
[Cursor CLI](credentials.md#cursor-cli).

Notes:

- On the first start, the template makes `~/.cursor/cli-config.json` with
  `"network": {"useHttp1ForAgent": true}`. All requests then go to
  `api2.cursor.sh`, the one host that the sandbox allows. Do not remove this
  setting.
- With no API key, Cursor CLI asks you to log in. The tokens of such a login
  stay in the sandbox, in `~/.config/cursor/auth.json`. Use an API key.
- The sandbox cannot use the API key to make or read other credentials of
  your account. The gateway refuses these requests.
- Cursor CLI writes the name and the e-mail address of your account into
  `~/.cursor/cli-config.json`. `sandpit template save` leaves this file out
  of the template, so a new sandbox starts with the default settings.
- Cursor moved the work on this CLI into Grok Build on 30 November 2026. It
  continues to publish Cursor CLI. See [Grok](#grok).

## Droid

```console
$ sandpit secret set factory
$ sandpit run droid
```

Make the API key in the settings of your Factory account.

Notes:

- On the first start, the template makes `~/.factory/settings.json` with all
  folders trusted. Droid then does not ask if it can trust the workspace.
- In the terminal, Droid runs with the autonomy level `high`, its highest
  level. `droid exec` can skip all permission checks.
- By default, Factory gets the contents of your sessions
  (`cloudSessionSync`). To turn this off, give the argument when you make
  the sandbox: `sandpit run droid -- --no-cloud-sync`.
- With no API key, Droid shows its login page. This login needs hosts that
  the sandbox does not allow. Use an API key.

## Goose

```console
$ sandpit secret set openai
$ sandpit run goose
```

Goose works with each model provider. It has no default model:

- The template selects the first provider that has a secret, in this
  order: Anthropic, OpenAI, Google, OpenRouter, xAI, Mistral, Groq, Amazon
  Bedrock.
- When no model is selected, the first `sandpit run goose` starts the setup
  of Goose (`goose configure`). Select **Manual Configuration**, then the
  provider and a model. The setup can save the API key: this is only the
  placeholder.
- To select the provider and the model with no setup, give the two
  variables when you make the sandbox. `goose run` needs them, or the setup:

  ```console
  $ sandpit run goose --env GOOSE_PROVIDER=openai --env GOOSE_MODEL=MODEL
  ```

Goose keeps your configuration in `~/.config/goose/config.yaml`. Sandpit
writes its MCP entry into another file, `~/.config/goose/sandpit.json`.

## Grok

Grok Build is the coding agent of xAI, and the follower of Cursor CLI.

```console
$ sandpit secret set xai
$ sandpit run grok
```

With no API key, Grok Build shows its login page. A login with a Grok
account needs the hosts `auth.x.ai` and `cli-chat-proxy.grok.com`, and its
tokens stay in the sandbox. The sandbox does not allow these hosts. Use an
API key.

## Pi

```console
$ sandpit secret set anthropic
$ sandpit run pi
```

Pi works with each model provider. It selects a default model of a provider
that has a secret, Amazon Bedrock first and then Anthropic. To select
another one, use `/model` in Pi. You can also give the model when you make
the sandbox:
`sandpit run pi -- --provider PROVIDER --model MODEL`.

Notes:

- Pi has no permission prompts. `--approve` trusts the files of the
  workspace: Pi loads the extensions, the skills and the MCP servers of the
  `.pi` folder of your project. They run in the sandbox.
- The commands `/login` and `pi mcp` keep their tokens in the sandbox, in
  `~/.pi/agent/`.

## Gemini CLI and personal Google accounts

Since 18 June 2026, the Google login of Gemini CLI works only with a Gemini
Code Assist Standard or Enterprise licence. For a personal Google account,
use [Antigravity](#antigravity), or use Gemini CLI with a paid API key:

```console
$ sandpit secret set google
$ sandpit run gemini
```

## Agents with no adapter

You can run each command-line agent for Linux. Write an agent file for it.
See [Your own agents](#your-own-agents). These agents have no built-in
adapter in this version:

- **Aider.** Use the example
  [aider.yaml](../examples/agents/aider.yaml). It is not a built-in agent,
  because it needs Python 3.12 or earlier, and the base template has
  Python 3.13. It installs about 100 pinned Python packages, and not one
  archive with one checksum. Its last release is of February 2026.
- **Qwen Code.** It has no default provider and no default model, so each
  user must give an API address, a key and a model. To use it, install the
  npm package `@qwen-code/qwen-code` in an agent file, and write the address
  and the model in `env`.
- **Amp.** The agent does its work in a session at the servers of Amp, and
  not only in the sandbox. Sandpit cannot test it with no Amp account. Amp
  also publishes some versions each day, so a pinned version is soon too
  old.
