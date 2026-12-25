# Local models

An agent can use another model server in the place of its own model
service: a server on your computer, for example Ollama, a server in your
network, or OpenRouter. Sandpit gives the agent the address and the model,
opens only this server in the network policy, and checks that the server
has the model.

With a server on your computer, the agent sends the prompts and the code to
no model service on the internet. You need no API key and no account.

## Use a model on your computer

1. Start the server, and get a model that can call tools. For example, with
   Ollama:

   ```console
   $ ollama serve
   $ ollama pull MODEL
   ```

2. Run the agent with the provider and the model:

   ```console
   $ cd ~/src/my-app
   $ sandpit run claude --provider ollama --model MODEL
   ```

You do not need to change a configuration file of the agent. The server can
listen only on `localhost`, which is its default. Do not open it to your
network.

`sandpit inspect NAME` shows the model and the server of a sandbox.

## The agents

| Agent | API of the server that it uses |
| --- | --- |
| `claude` | Anthropic messages |
| `codex` | OpenAI responses |
| `copilot` | OpenAI chat completions |
| `goose` | OpenAI chat completions |
| `opencode` | OpenAI chat completions |
| `pi` | OpenAI chat completions |
| [An agent of your own](agents.md#a-model-server-for-your-own-agent), for example Aider | The API in the key `model` of its agent file |

The other built-in agents work only with the service of their vendor.

An agent sends long prompts, and it needs a model that can call tools. A
small model often answers with text and does nothing. Try the model on a
small task first.

Anthropic and OpenAI make their agents for their own models. They do not
give support for another model.

## The servers

For the local servers, Sandpit knows the usual address. If your server
listens at another address, add `--base-url`, for example
`--base-url http://localhost:9000`.

### Ollama

```console
$ OLLAMA_CONTEXT_LENGTH=65536 ollama serve
$ ollama pull MODEL
$ sandpit run codex --provider ollama --model MODEL
```

The usual address is `http://localhost:11434`. When you give a model with no
tag, Ollama uses the tag `latest`. When the Ollama app already runs, set the
context length in its settings.

### LM Studio

```console
$ lms server start
$ lms get MODEL
$ sandpit run opencode --provider lmstudio --model MODEL
```

The usual address is `http://localhost:1234`. Set the context length of the
model in LM Studio when you load it.

### llama.cpp

```console
$ llama-server -m MODEL.gguf --alias my-model -c 65536
$ sandpit run pi --provider llamacpp --model my-model
```

The usual address is `http://localhost:9931`. Sandpit also tries port 8080,
which older versions of `llama-server` use.

### vLLM

```console
$ vllm serve MODEL --served-model-name my-model --enable-auto-tool-choice --tool-call-parser PARSER
$ sandpit run claude --provider vllm --model my-model
```

The usual address is `http://localhost:8000`. The parser depends on the
model: see the vLLM documentation. For Claude Code, give the model a name
with no `/`.

### Another server with an OpenAI API

```console
$ sandpit run goose --provider openai-compatible --base-url https://models.example.com/v1 --model MODEL
```

Give the URL in front of `/chat/completions`. When the URL has no path,
Sandpit adds `/v1`. Codex needs a server with the responses API
(`/responses`).

### Another server with an Anthropic API

```console
$ sandpit run claude --provider anthropic-compatible --base-url https://models.example.com --model MODEL
```

Give the URL in front of `/v1/messages`.

### OpenRouter

```console
$ sandpit secret set openrouter
$ sandpit run claude --provider openrouter --model VENDOR/MODEL
```

OpenRouter is a service on the internet, so it gets the prompts and the
code. The key stays on the host: the sandbox gets a placeholder. See
[Credentials](credentials.md).

## The options

| Option | Meaning |
| --- | --- |
| `--provider NAME` | The kind of the server: `ollama`, `lmstudio`, `llamacpp`, `vllm`, `openai-compatible`, `anthropic-compatible` or `openrouter`. `none` means the model service of the agent. |
| `--model NAME` | The name of the model on the server. Without it, Sandpit uses the only model of the server. |
| `--base-url URL` | The address of the server, as a program on the host uses it. The compatible providers need it. |
| `--context-window N` | The context window of the model in tokens. See [The context window](#the-context-window). |

`sandpit run` and `sandpit create` have the options. An
[environment file](environment-files.md#model-server) has the key `model`.

The options before `--` are for Sandpit. The arguments after `--` go to the
agent. So `sandpit run claude -- --model NAME` selects a model of the
service of the agent.

With a [remote daemon](remote.md), `localhost` is the computer of the
daemon, and not your computer.

## A default for each agent

To use a model server in each new sandbox of an agent, add `agent_models` to
`settings.yaml` (see [Configuration](configuration.md)):

```yaml
agent_models:
  opencode:
    provider: ollama
    name: MODEL
  "*":
    provider: lmstudio
    name: MODEL
```

The key `"*"` is for each agent that has no entry of its own. An agent that
cannot use the server keeps its own model service, and the create gives a
warning. For an agent that must not get the server of `"*"`, add an entry
with `provider: none`.

The options of a command win over the settings. For example, this command
uses the model service of the agent for one sandbox:

```console
$ sandpit run opencode --provider none
```

A change of the settings applies to new sandboxes. A sandbox keeps its model
server and its model. To change them, make a sandbox with another name, or
remove the sandbox and make it again.

## The check of the server

Before the create, the daemon asks the server for its models. When the
server does not run or does not have the model, the create stops with an
error that names them:

```text
Error: Ollama does not answer at http://localhost:11434: the connection was refused
Hint: Start the server with: ollama serve. If it listens at another address, give the address with --base-url.
```

A sandbox that exists starts also when the server does not run. The command
then gives the same text as a warning.

## Network access

The sandbox cannot use `localhost` of your computer. The agent gets the
address `http://host.sandpit.internal:PORT`, and the gateway connects it to
`localhost:PORT` on the host. The sandbox gets rules for this server only:

- The rules open one port. The other ports of your computer stay closed.
- The rules are for one sandbox. Other sandboxes cannot use the server.
- For a server on your computer or in your local network, the rules open
  only the calls of an agent: the list of the models, and the requests to a
  model. A sandbox cannot get, change or remove a model.
- The sandbox does not get the rules and the credentials of the model
  service that the agent does not use.
- The sandbox still gets the credentials of a service that also has another
  use, for example `aws` and `github`.

The rules apply in all [presets](network-policy.md#presets). To use an agent
with no internet access, select the preset `deny-all`. A deny rule wins: when
it closes the server, the create stops with an error.

The rules go away with the sandbox.

### A server on another computer

Give the address of the server:

```console
$ sandpit run claude --provider ollama --base-url http://192.168.1.20:11434 --model MODEL
```

The sandbox gets rules for this address and port. When the base URL has a
host name with a private address, the sandbox gets rules for this address
too. The daemon looks up the name again at each start of the sandbox.

On macOS 15 and later, the daemon can need your permission for the local
network. See
[macOS does not let a sandbox use the local network](troubleshooting.md#macos-does-not-let-a-sandbox-use-the-local-network).

`http://` has no encryption. Each computer on the way can read the prompts
and the code. Use it only in a network that you trust.

A model server in another sandbox does not work, because no rule opens a
[published port of a sandbox](network-policy.md#published-ports-of-other-sandboxes).

## Keys

A server on your computer needs no key. Most agents do not start with no
key, so the agent gets the text `no-key`. If your server needs a key, start
it with no key: only the programs on your computer and the sandboxes with a
rule can use it.

For a server on another computer, make a
[custom secret](credentials.md#custom-secrets) for its host before the
create. The agent gets the placeholder, and the gateway writes the key into
the requests to this host:

```console
$ sandpit secret set-custom my-models --host models.example.com
$ sandpit run goose --provider openai-compatible --base-url https://models.example.com/v1 --model MODEL
```

The gateway writes a key only into a request with `https://`.

## The context window

The context window is the number of tokens that the model can use at one
time. A coding agent needs 64000 tokens or more. When the window of the
server is smaller, some servers remove the start of the conversation and
give no error. The agent then forgets its task.

Set the context window on the server. Sandpit reads the value when the
server gives it, as llama.cpp and vLLM do. For another local server, Sandpit
tells the agent that the window has 65536 tokens. If your server has another
value, give it with `--context-window`.

## Notes

- Codex and Claude Code can show a note that they do not know the model. The
  note is not an error.
- Claude Code uses the model also for its small tasks and for its
  subagents.
- Codex has no web search with another model server, because the search is a
  tool of OpenAI.
- A [template that you save](templates.md#save-a-sandbox-as-a-template) from
  a sandbox does not have the model server. A new sandbox with the template
  uses your settings and options.
- In a sandbox with [kits](kits.md), the options apply to the agent that you
  name. The program of the kit must read the variables or the files of this
  agent.
- `sandpit move` keeps the model server. See
  [What moves](remote.md#what-moves).
- In a client of the [API](api.md), a token with the scope `run` can use the
  server of the settings and OpenRouter. Each other server needs the scope
  `admin`, because the daemon connects to it.

## Problems

| Problem | What to do |
| --- | --- |
| "does not answer at" | Start the server. Check the port, and give it with `--base-url`. |
| "does not have the model" | The error gives the models of the server. Use one of them, or get the model. |
| "does not answer as" | Another program uses the port. Give the correct address with `--base-url`. |
| "needs an API key" | Set the secret, for example `sandpit secret set openrouter`. |
| The agent waits a long time for the first answer. | The server loads the model, and reads the long prompt of the agent. Try a smaller model. |
| The agent writes text that looks like a tool call, and does nothing. | The model or the server does not support tools. Use another model. For vLLM, use the options for tools. |
| The agent forgets the task. | Set a larger [context window](#the-context-window) on the server. |
| A request of the agent gets the status 403. | See the reason with `sandpit policy log`. The server is open only for the calls of an agent. |
