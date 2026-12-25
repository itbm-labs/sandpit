# Agents

An agent adapter tells Sandpit how to run a coding agent: the template, the
start command, the credential services and the network hosts. This page
gives the built-in agents, and what is special for each one.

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
[Built-in services](credentials.md#built-in-services).

To start an agent, set its secret and run it in your project:

```console
$ sandpit secret set anthropic
$ sandpit run pi
```

- The real secret stays on the host. The sandbox gets a placeholder, and
  the gateway writes the real value into the requests to the hosts of the
  service.
- Each agent runs its tools with no approval prompts, because the sandbox
  is the isolation boundary.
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

You can run each command-line agent for Linux in a template of your own. See
[Other agents](templates.md#other-agents). These agents have no adapter in
this version:

- **Amp.** The agent does its work in a session at the servers of Amp, and
  not only in the sandbox. Sandpit cannot test it with no Amp account. Amp
  also publishes some versions each day, so a pinned version is soon too
  old.
- **Qwen Code.** It has no default provider and no default model, so each
  user must give an API address, a key and a model.
- **Aider.** It needs Python 3.12 or earlier, and the base template has
  Python 3.13. It installs about 100 pinned Python packages, and not one
  archive with one checksum. Its last release is of February 2026.
