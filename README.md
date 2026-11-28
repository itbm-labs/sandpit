# Sandpit

Sandpit runs coding agents, such as Claude Code, Codex and Gemini CLI, in
isolated sandboxes on your own computer. The agent can work with no
permission prompts, and your host stays safe when the agent does something
wrong.

Sandpit is open source (Apache 2.0). It is an alternative to Docker
Sandboxes, with the same command style. It needs no account and no sign-in,
and it sends no telemetry.

## How Sandpit keeps the host safe

- **Isolation.** Each sandbox has its own kernel boundary. Phase 1 uses
  gVisor, a user-space kernel. MicroVMs come in phase 2.
- **Only the workspace.** The sandbox sees your project folder and the
  folders that you add. It does not see the other files of the host.
- **One network path.** The only network card of a sandbox connects to a
  gateway on the host. The gateway applies your network policy and blocks
  each host that the policy does not allow. The default preset, `balanced`,
  allows only model APIs, package registries, code hosts, container
  registries and OS package mirrors.
- **No real credentials in the sandbox.** Your API keys stay in the host
  keychain. The agent sees only a placeholder. The gateway writes the real
  key into requests to the correct host only.
- **A record of each connection.** The daemon records each network decision.
  `sandpit policy log` shows them.

Read [docs/security.md](docs/security.md) for the threat model and for the
limits of phase 1.

## Status

Sandpit is in **phase 1**. Phase 1 is a Linux release for x86-64 and Arm64
with:

- the gVisor backend,
- the egress gateway with presets, host, CIDR, HTTP method and path rules,
  DNS filtering, approvals and a policy log,
- credential injection for the built-in services (Anthropic, OpenAI, Google,
  GitHub, Mistral, Groq, xAI and OpenRouter),
- direct-mount and mountless workspaces,
- the agents Claude Code, Codex and Gemini CLI, and a plain shell,
- the `sandpit` CLI, the local REST API over a Unix socket, an OpenAPI file
  and a Go SDK.

Later phases add microVMs on Linux and macOS (phase 2), Windows (phase 3),
clone and review workspace modes (phases 2 and 3), port publishing
(phase 2), OAuth logins (phase 3), a desktop app (phase 3), kits (phase 4)
and remote daemons (phase 4).

## Install

You need Linux on x86-64 or Arm64. See [docs/install.md](docs/install.md)
for the full requirements.

### From a package

1. Download the `.deb` or `.rpm` package for your architecture from the
   [releases page](https://github.com/itbm/sandpit/releases).
2. Install the package:

   ```console
   $ sudo apt install ./sandpit_*_amd64.deb      # Debian and Ubuntu
   $ sudo dnf install ./sandpit-*.x86_64.rpm     # Fedora
   ```

3. Start the daemon as your own user:

   ```console
   $ systemctl --user enable --now sandpitd
   ```

4. Check the host:

   ```console
   $ sandpit doctor
   ```

The packages contain gVisor `runsc`.

### From source

1. Install Go (see `go.mod` for the version), GNU make and Git.
2. Install gVisor `runsc` and the `uidmap` package. See
   [docs/install.md](docs/install.md).
3. Build and install Sandpit:

   ```console
   $ git clone https://github.com/itbm/sandpit.git
   $ cd sandpit
   $ make build
   $ sudo make install
   ```

4. Start the daemon:

   ```console
   $ systemctl --user daemon-reload
   $ systemctl --user enable --now sandpitd
   ```

## A first session

```console
$ sandpit secret set anthropic       # asks for the key and puts it in the keychain
$ cd ~/src/my-app
$ sandpit run claude                 # makes the sandbox claude-my-app and attaches
$ sandpit policy log --follow        # in a second terminal
$ sandpit policy allow network api.stripe.com --sandbox claude-my-app
$ sandpit stop claude-my-app
```

1. `sandpit secret set anthropic` puts your Anthropic API key in the host
   keychain.
2. `sandpit run claude` makes the sandbox `claude-my-app` for this folder,
   starts Claude Code in it, and attaches your terminal. The sandbox sees
   `~/src/my-app` at the same path. The first run builds the Claude Code
   template on your computer, which can take some minutes. The agent
   templates are not published: Sandpit builds each one once for each
   version, from the base template `ghcr.io/sandpit/base:1`. See
   [docs/templates.md](docs/templates.md#agent-templates-on-first-use).
3. `sandpit policy log --follow` shows each connection that the sandbox
   opens, and the decision.
4. `sandpit policy allow network` lets the sandbox reach one more host.
5. `sandpit stop` stops the sandbox. Its disk stays. The next
   `sandpit run claude` in the same folder uses the same sandbox again.

See [docs/quickstart.md](docs/quickstart.md) for more.

## Documentation

| Page | Contents |
| --- | --- |
| [Install](docs/install.md) | Requirements, packages, build from source, the daemon service. |
| [Quickstart](docs/quickstart.md) | Your first sandboxes, step by step. |
| [Concepts](docs/concepts.md) | Sandboxes, agents, templates, workspaces, the daemon and the helper. |
| [Network policy](docs/network-policy.md) | Presets, rules, DNS, host services, approvals and the policy log. |
| [Credentials](docs/credentials.md) | Built-in services, placeholders and the secret store. |
| [Workspaces](docs/workspaces.md) | Workspace modes, mounts, Git protection and worktrees. |
| [Templates](docs/templates.md) | Official and custom templates, and their labels. |
| [CLI reference](docs/cli.md) | All the commands and options of the `sandpit` CLI. |
| [Configuration](docs/configuration.md) | `settings.yaml` and the file locations. |
| [API](docs/api.md) | The local REST API and the Go SDK. |
| [Security](docs/security.md) | The threat model and the limits of phase 1. |
| [Troubleshooting](docs/troubleshooting.md) | Common problems and their solutions. |

## Contributing

Read [CONTRIBUTING.md](CONTRIBUTING.md). Each commit needs a sign-off under
the Developer Certificate of Origin (`git commit -s`). To report a
vulnerability, read [SECURITY.md](SECURITY.md).

## Licence

Sandpit uses the [Apache License 2.0](LICENSE). See [NOTICE](NOTICE) for the
third-party parts in the release packages.

Docker and Docker Sandboxes are trademarks of Docker, Inc. Sandpit is not
part of Docker, Inc. and Docker, Inc. does not support it. This page uses
the name only to describe compatibility.
