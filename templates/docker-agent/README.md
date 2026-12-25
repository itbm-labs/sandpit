# Sandpit template for Docker Agent

The official template `docker-agent` adds Docker Agent to the
[base template](../base/README.md) `docker`. The `docker-agent` agent of Sandpit uses
this template. Sandpit does not publish the image. The Sandpit binaries
contain this folder, and the first `sandpit run docker-agent` makes the
template on your computer. See
[Agent templates on first use](../../docs/templates.md#agent-templates-on-first-use).

```console
$ sandpit secret set openai
$ sandpit run docker-agent
```

## Labels

| Label | Value |
| --- | --- |
| `io.sandpit.agent.name` | `docker-agent` |
| `io.sandpit.agent.version` | The version of the agent |
| `io.sandpit.agent.command` | `["docker-agent","run","--yolo","/etc/docker-agent/sandpit.yaml"]` |
| `io.sandpit.agent.services` | `["anthropic","openai","google","aws","openrouter","groq","mistral","xai","github"]` |
| `io.sandpit.agent.rules` | `["api.anthropic.com:443","api.openai.com:443","generativelanguage.googleapis.com:443","openrouter.ai:443","api.groq.com:443","api.mistral.ai:443","api.x.ai:443","models.dev:443"]` |
| `io.sandpit.agent.env` | `{"TELEMETRY_ENABLED":"false","DOCKER_AGENT_HIDE_TELEMETRY_BANNER":"1","DOCKER_AGENT_NO_TOUR":"1"}` |

- Docker Agent runs the agent file `/etc/docker-agent/sandpit.yaml` with all
  tool calls allowed (`--yolo`), because the sandbox is the isolation
  boundary.
- The agent file is the default agent of Docker Agent, with one more
  toolset: the MCP gateway of the sandbox, with the name `mcp-gateway`. The
  entry reads the variables `MCP_GATEWAY_URL` and
  `MCP_SENTINEL_TOKEN_NAME` when Docker Agent starts. The file holds no
  token. The gateway has a private address, and Docker Agent does not
  connect to a private address unless the entry allows it. Thus the entry
  has `allow_private_ips: true`. When the MCP gateway of the sandbox is off, Docker Agent shows a
  warning for this toolset and continues with its other tools. See
  [MCP servers](../../docs/mcp.md).
- The default agent uses the first model provider of its list that has a
  key: OpenAI, Anthropic or Google. To use another provider, give a model
  to the agent, for example `sandpit run docker-agent -- --model
  groq/MODEL`.
- The sandbox gets the placeholders of the model providers that you have
  set a secret for, for example `OPENAI_API_KEY` or `ANTHROPIC_API_KEY`, and
  of `github`. For Amazon Bedrock, it gets `AWS_ACCESS_KEY_ID` and
  `AWS_SECRET_ACCESS_KEY`. See
  [Amazon Bedrock](../../docs/credentials.md#amazon-bedrock). The real
  values stay on the host.
- The sandbox allows the API hosts of the model providers on port 443 in
  all policy presets. It also allows `models.dev:443`, where Docker Agent
  gets its model catalogue. Without this host, Docker Agent uses the
  catalogue in its binary.
- Docker Agent can also use GitHub Copilot models with `GITHUB_TOKEN`.
  Sandpit does not support this, because the `github` service has no
  Copilot host.
- The variables of the env label turn off the telemetry, the telemetry
  banner and the first-run tour.
- To run an agent file of your own, put it in the workspace. Then run it
  in a shell of the sandbox, for example `sandpit exec -it NAME --
  docker-agent run --yolo my-agent.yaml`. Your file gets the MCP gateway
  only when it has an entry that reads the two variables and has
  `allow_private_ips: true`.
- To get a new version of Docker Agent, use `sandpit agent update
  docker-agent`. See [Agent versions](../../docs/templates.md#agent-versions).

## Build

The first `sandpit run docker-agent` makes the template. To make it before
that, or again after an update of the base template:

```console
$ sandpit template build --official docker-agent
```

The Sandpit project does not redistribute Docker Agent. The daemon
downloads the release binary from GitHub and checks its SHA-256. GitHub
sends the download to its asset host,
`release-assets.githubusercontent.com`.

`DOCKER_AGENT_VERSION` is the release tag of Docker Agent.
`DOCKER_AGENT_SHA256_AMD64` and `DOCKER_AGENT_SHA256_ARM64` are the SHA-256
values of the release binaries (`docker-agent-linux-amd64` and
`docker-agent-linux-arm64`). The release has no checksum file. Each Sandpit
release pins one version. To find the values for a new version, download
the two binaries and compute their SHA-256:

```console
$ for arch in amd64 arm64; do
    curl -fsSL "https://github.com/docker/docker-agent/releases/download/vX.Y.Z/docker-agent-linux-${arch}" | sha256sum
  done
```

To build another version from the Dockerfile, give the three build arguments
and a name of your own:

```console
$ sandpit template build --official docker-agent --build-arg DOCKER_AGENT_VERSION=vX.Y.Z \
    --build-arg DOCKER_AGENT_SHA256_AMD64=... --build-arg DOCKER_AGENT_SHA256_ARM64=... -t my-docker-agent:1
$ sandpit run docker-agent --template my-docker-agent:1
```

`--base` changes the base image. This build runs in a builder sandbox, and
the network policy must allow its hosts. See
[Customise an agent template](../../docs/templates.md#customise-an-agent-template).

The build with the Dockerfile checks the agent file `sandpit.yaml` with no
network. If a new version of Docker Agent changes the configuration format
or its default agent, the build stops. CI does this build for each change
of the template.
