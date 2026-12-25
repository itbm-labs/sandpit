# Agents

An agent adapter tells Sandpit how to run a coding agent: the template, the
start command, the credential services and the network hosts. This page
gives the built-in agents and shows how `sandpit run` starts an agent, how you
give it a task with no terminal, and how it goes on with an earlier
conversation. It also tells how a sandbox gets your own instructions, skills
and commands, and how to add [an agent of your own](#your-own-agents). The last
sections give what is special for some built-in agents.

For the credentials of the agents, see [Credentials](credentials.md).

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

To start an agent, set its secret and run it in your project. See
[Start an agent](#start-an-agent).

- The real secret stays on the host. The sandbox gets a placeholder, and
  the gateway writes the real value into the requests to the hosts of the
  service.
- Each agent runs its tools with no approval prompts, because the sandbox
  is the isolation boundary. To keep the prompts, see
  [Permission prompts](#permission-prompts).
- Sandpit does not publish an image with an agent. The first use of an
  agent downloads the program from its vendor and makes the template on
  your computer. See
  [Agent templates on first use](templates.md#agent-templates-on-first-use).
- Each Sandpit version has a tested version of each agent, and turns off the
  auto-updater of the agent. To use another version, see
  [Agent versions](templates.md#agent-versions).
- The sandbox allows the hosts of the agent in all policy presets. See
  [Agent rules](network-policy.md#agent-rules). The telemetry hosts of the
  vendors are not in these rules. But Codex can send usage data to
  `chatgpt.com`, a host that its ChatGPT login needs. To turn this off for a
  run, use `sandpit run codex -- -c analytics.enabled=false`.

## Start an agent

```console
$ sandpit secret set anthropic
$ cd ~/src/my-app
$ sandpit run claude
```

- The first run in a folder makes a sandbox. A later run uses the same
  sandbox: it starts the sandbox when it is stopped, and it starts the agent
  when the agent has ended.
- When the agent still runs, `sandpit run` attaches your terminal to it.
- To detach, press Ctrl-P, then Ctrl-Q. The agent continues to run.
- When the agent ends, `sandpit run` returns its exit code. The sandbox
  continues to run, and a line shows the command that stops it.
- When you stop the sandbox from another terminal, `sandpit run` ends too,
  and a line shows the command that starts it again.

The agent starts at its input prompt. It does not ask for a theme, a login
or the trust of the folder, because Sandpit answers these questions in the
sandbox. See
[First start of an agent](configuration.md#first-start-of-an-agent).

OpenCode installs a package from the npm registry at its first start in a
sandbox. Its screen can stay empty for some time, mainly on the gVisor
backend.

### Give arguments to the agent

The arguments after `--` go to the agent:

```console
$ sandpit run claude -- --verbose
```

- The arguments belong to this run only. The sandbox does not keep them, and
  the next `sandpit run claude` starts the agent with no arguments.
- When the agent of the sandbox runs already, it cannot get new arguments.
  `sandpit run` tells you so, and asks if it can attach with no arguments.
  With `--no-input`, the command fails.
- To keep arguments in a sandbox, give them to
  `sandpit create claude -- ARGS`. Each start of the agent in this sandbox
  then uses them, also a start of the desktop app. The arguments of a
  sandbox that an earlier version of `sandpit run` made stay too. For one
  run with no arguments, put `--` at the end of the command:
  `sandpit run claude --`.

### Run an agent with no terminal

When the input or the output of `sandpit run` is not a terminal, the agent
gets no terminal in the sandbox. The output has no control characters of a
terminal, and the agent reads the input of the command. This run does not
use the terminal session of the agent, so it also works while the agent runs
in another terminal:

```console
$ sandpit run shell -- -c 'npm test' > test.log
```

Most agents need a terminal, unless their arguments give them a task. To
give a task to an agent, use `--prompt`.

## Give an agent one task

`--prompt` gives the agent one task. The agent does the task, prints its
answer and ends. The exit code of `sandpit run` is the exit code of the
agent, so you can use the command in a script:

```console
$ sandpit run claude --prompt "fix the failing test"
```

- Sandpit starts each agent with the command that it has for a task, for
  example `claude -p` or `codex exec`. The arguments after `--` go to this
  command too.
- With `--prompt -`, the command reads the task from its input:

  ```console
  $ sandpit run codex --prompt - < task.md
  ```

- The agent can read the input of the command as text for the task:

  ```console
  $ git diff | sandpit run claude --prompt "review this change"
  ```

- The task does not use the terminal session of the agent. You can give a
  task while the agent runs in another terminal.
- After the task, the sandbox continues to run. `sandpit stop NAME` stops
  it.
- An error of Sandpit gives the exit code 125, for example a wrong option or
  a daemon that does not answer.
- The agent `shell` takes no task. Use `sandpit exec NAME -- COMMAND`.

The API and the SDKs have the same function. See
[Run an agent](api.md#run-an-agent) and
[Give an agent one task](sdks.md#give-an-agent-one-task). An MCP client on
the host has the tool `agent_run`. See [MCP servers](mcp.md).

## Continue the last conversation

The conversations of an agent stay on the disk of the sandbox, also after a
stop. A new start of the agent makes a new conversation. To go on with the
last one, use `--continue`:

```console
$ sandpit run claude --continue
```

- When the sandbox is stopped, the command starts it first.
- When the command makes a new sandbox, the sandbox first gets the last
  conversation of this agent in the folder from the
  [conversation history](history.md). This works for Claude Code, Codex,
  Gemini CLI and Copilot CLI.
- When the agent has no conversation in this sandbox, it starts a new one,
  and a line tells you so. Claude Code also does this when the only
  conversation is from `--prompt`. To continue that one, use `--prompt TEXT
  --continue`.
- When the agent runs already, the command attaches to it. To continue an
  earlier conversation, end the agent first.
- `--continue` works with `--prompt`: the task goes to the last
  conversation.
- When a `sandpit run` with no `--continue` starts a new conversation, and
  the sandbox has an older one, a line shows the command that continues it.
  An agent can hide this line while it runs. The line shows again when the
  agent ends.

In the terminal dashboard, select the sandbox and press `c`. In the desktop
app, use the button **Continue the last conversation** of the terminal.

| Agent | What Sandpit adds to the command | Which conversation |
| --- | --- | --- |
| `claude` | `--continue` | The last one of the workspace folder. Claude Code does not open a conversation of `--prompt` in a terminal. `--prompt` with `--continue` opens each one. |
| `codex` | `resume --last` | The last one of the workspace folder |
| `gemini` | `--resume latest` | The last one of the workspace folder |
| `copilot` | `--continue` | The last one of all folders in the sandbox |
| `opencode` | `--continue` | The last one of the workspace folder |
| `docker-agent` | `--session -1` | The last one of all folders in the sandbox |
| `kiro` | `--resume` | The last one of the workspace folder |
| `antigravity` | `--continue` | The last one |
| `cursor` | `--continue` | The last one |
| `droid` | `--resume --last` | The last one. `--continue` does not work with `--prompt`, because `droid exec` continues only a session with a given ID. |
| `goose` | `--resume` | The last one of all folders in the sandbox |
| `grok` | `--continue` | The last one |
| `pi` | `--continue` | The last one |

Sandpit does not check first that a conversation exists for `kiro`,
`antigravity`, `cursor`, `droid`, `grok` and `pi`.

To select an older conversation, give the option of the agent after `--`,
for example `sandpit run claude -- --resume`. The options of these agents
are different:

| Agent | Select a conversation |
| --- | --- |
| `antigravity` | `sandpit run antigravity -- --conversation ID` |
| `goose` | `sandpit run goose -- --resume --session-id ID` |
| `grok` | `sandpit run grok -- --resume ID` |

## Permission prompts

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
- `--ask` changes only the agent session. With `--prompt`, the agent has no
  terminal, so nobody can answer. The command for
  [one task](#give-an-agent-one-task) keeps the permission flags.
- An [environment file](environment-files.md) has the key `ask`.

## Share your configuration of an agent

You can have your own instructions, skills and commands for an agent in your
home folder, for example `~/.claude/CLAUDE.md`. A sandbox does not see your
home folder. Sandpit can give a sandbox a read-only copy of these files.
This is off until you turn it on:

- **For one sandbox:** `sandpit run claude --agent-config`, or
  `sandpit create claude --agent-config`. `--agent-config=false` leaves the
  files out, also when the setting is on.
- **For all sandboxes:** set `agent_config: share` in `settings.yaml`. The
  desktop app has the same setting on the page **Settings**.

When you have such files, the first `sandpit run` or `sandpit create` that
makes a sandbox in a terminal asks one time if Sandpit can share them. The
answer goes to `agent_config`.

### The files that a sandbox gets

The list of the files is fixed for each agent. A path starts at your home
folder:

| Agent | Instructions | Skills | Other files |
| --- | --- | --- | --- |
| `claude` | `.claude/CLAUDE.md` | `.claude/skills` | `.claude/rules`, `.claude/commands`, `.claude/agents` |
| `codex` | `.codex/AGENTS.override.md`, else `.codex/AGENTS.md` | `.agents/skills`, `.codex/skills` | `.codex/prompts` (only earlier versions of Codex read them) |
| `gemini` | `.gemini/GEMINI.md` | `.gemini/skills`, `.agents/skills` | `.gemini/commands` |
| `copilot` | `.copilot/copilot-instructions.md` | `.copilot/skills`, `.agents/skills` | `.copilot/instructions`, `.copilot/agents` |
| `opencode` | `.config/opencode/AGENTS.md`, else `.claude/CLAUDE.md` | `.config/opencode/skills`, `.agents/skills`, `.claude/skills` | `.config/opencode/commands`, `.config/opencode/agents` |
| `kiro` | None | `.kiro/skills` | `.kiro/steering`, `.kiro/prompts` |
| `docker-agent` | `AGENTS.md` | `.agents/skills` | None |
| `antigravity` | `.gemini/GEMINI.md` | `.gemini/antigravity-cli/skills`, `.gemini/skills`, `.gemini/config/skills`, `.agents/skills` | None |
| `cursor` | None | `.cursor/skills`, `.agents/skills` | None |
| `droid` | `.factory/AGENTS.md` | `.factory/skills`, `.agents/skills` | `.factory/commands`, `.factory/droids` |
| `goose` | `.config/goose/AGENTS.md` | `.config/goose/skills`, `.agents/skills`, `.claude/skills` | None |
| `grok` | `.grok/AGENTS.md` | `.grok/skills`, `.agents/skills` | None |
| `pi` | `.pi/agent/AGENTS.md` | `.pi/agent/skills`, `.agents/skills` | `.pi/agent/prompts` |

- In a folder of the column "Other files", only the files that the agent
  reads count: `.md` files, and `.toml` files for `.gemini/commands`.
- OpenCode also accepts the folder names `skill`, `command` and `agent`.
- A skill is a folder with the file `SKILL.md`. Its other files, for example
  scripts, come with it.

A sandbox never gets these parts of your configuration:

- logins and keys,
- the history and the conversations of the agent,
- settings files, because they can hold hooks, environment variables, MCP
  servers and permissions,
- plug-ins and tools that the agent loads as code,
- the agents of Kiro CLI, because their files hold hooks and MCP servers.

To add a skill to sandboxes from a folder or a Git repository, see
[Skills](skills.md).

To give a sandbox MCP servers, use the MCP gateway. See
[MCP servers](mcp.md).

### How it works

1. At each start of the sandbox, the daemon makes a new copy of the files
   from the home folder of the user that runs the daemon. A change on the
   host shows in the sandbox at its next start.
2. The sandbox sees the copy read-only at `/run/sandpit-config`. The
   agent finds each skill and each file through a link in its own folder.
3. Your instructions become a marked section at the start of the
   instruction file in the sandbox. The other text of that file stays.

- An item that the sandbox already has under the same name wins.
- A sandbox cannot change your files. With the setting off, the next start
  removes the copy and the links from the sandbox.
- `sandpit template save` leaves these files out of the template.
- A file that `CLAUDE.md` imports with `@` is not in the copy.
- Sandboxes with a [workload kit](kits.md) do not get these files.

The daemon does not copy an item in these cases. A warning names the item:

- A link inside a skill or a folder leads out of it.
- A link leads to a folder with keys or logins, for example `~/.ssh`.
- A link leads to a file with another ending, for example from `CLAUDE.md`
  to `notes.txt`.
- A program in a sandbox can make a link on the way to the item. See
  [Links to a dotfiles folder](#links-to-a-dotfiles-folder).
- The name of a file is a usual name of a login or a key, for example
  `.env` or `id_ed25519`.
- The item is too large. The limits are 256 KiB for the instructions,
  16 MiB for a file, 128 MiB for all files, and 1000 items.

To see the warnings, run `sandpit inspect NAME`.

### Links to a dotfiles folder

An item of the list can be a link to another folder, for example to a
dotfiles repository. The sandbox then gets a copy of its target, and a
warning names the link. The link must be in your home folder or in a folder
of the list, for example in `~/.claude` or in `~/.claude/skills`.

The daemon does not follow a second link that leaves its own folder. An
example is a link from `~/.claude/CLAUDE.md` to `~/dotfiles/CLAUDE.md`, when
`~/dotfiles/CLAUDE.md` is also a link to another folder. The reason is that
`~/dotfiles` can be the workspace of a sandbox. A program in that sandbox can
put a link to each of your files there. If you made the second link, let the
first link lead to the last file or folder.

- A link in a folder that your user cannot change, for example in
  `/nix/store`, can lead to each folder.
- When a sandbox has a writable mount of `~/.claude` itself, the daemon also
  does not follow the links in `~/.claude` that leave their folder.
- A link to a skill must lead to the folder with the file `SKILL.md`. A link
  to a folder with more than one skill does not count.

The agent does what these files tell it, and it can run the scripts of a
skill in the sandbox. They have only the access of the sandbox. Each program
in the sandbox can read the copy, so keep keys out of these files.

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
| `resume` | The arguments after the start command that open the last conversation. `sandpit run --continue` uses them. An agent file cannot tell how to continue a conversation with `--prompt`, so `--continue` does not work with `--prompt`. |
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
