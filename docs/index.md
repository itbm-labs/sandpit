# Sandpit documentation

Sandpit runs coding agents, such as Claude Code, Codex and Gemini CLI, in
isolated sandboxes on your own computer. This page lists all the pages of
the documentation. When you are new to Sandpit, read the pages of the first
part in their order.

There is no release yet. You build Sandpit from source, and it works on
Linux. See [Status](status.md) for macOS and Windows.

## Get started

1. [Your first run](guides/first-run.md): from the source code to the first
   change that you apply, with no API key.
2. [Quickstart](quickstart.md): the daily work with an agent, step by step.
3. [Install Sandpit](install.md): the requirements, the packages, the build
   from source and the daemon service.
4. [Concepts](concepts.md): the parts of Sandpit, and how they work
   together.
5. [Questions and answers](faq.md): what new users ask, for example about
   accounts, isolation, keys, agents and the disk.

Move to Sandpit:

- [Comparison with other products](comparison.md): Sandpit, Docker
  Sandboxes, microsandbox, Lima, dev containers and the sandbox of an agent.
- [Move from Docker Sandboxes](migrate-from-docker-sandboxes.md): the
  commands, the policy, the secrets and the environment file.
- [Move your agent into a sandbox](migrate-to-a-sandbox.md): from the host,
  from a Git worktree or from a dev container.

The [examples](../examples/README.md) are small projects that you can copy:
an environment file, a template, a program with an SDK and a CI job.

When something does not work, read [Troubleshooting](troubleshooting.md).
To find the cause of a message, search the page
[Error messages](error-messages.md).

## Guides

Do one task, step by step:

- [Your own agent](guides/own-agent.md): run an agent that Sandpit does not
  know.
- [Git](guides/git.md): select a workspace mode, review the commits, sign
  them and push.
- [Private registries](guides/private-registries.md): private images and
  packages, and the proxy of a company.
- [Network rules](guides/network-rules.md): find a blocked host, and write
  the rules for a project or a team.
- [CI and jobs with no terminal](guides/ci.md): run an agent in a script, a
  CI job or a timer.
- [A remote server](guides/remote-server.md): run your sandboxes on another
  computer.
- [Editors and desktop apps](guides/editors.md): connect an editor or a
  desktop agent app to a sandbox.

Work with sandboxes:

- [Agents](agents.md): start an agent, give it a task with no terminal, and
  go on with a conversation.
- [Your personal setup](personal.md): your dotfiles, packages, shell and
  Git identity in each sandbox, and the clipboard.
- [Workspaces](workspaces.md): direct mode, clone mode, review mode, mounts
  and Git protection.
- [Checkpoints and forks](checkpoints.md): save the state of a sandbox, go
  back to it, and make more sandboxes from it.
- [Parallel agents and pull requests](parallel-agents.md): run one prompt in
  more than one sandbox, compare the results and open a pull request.
- [Package caches](package-caches.md): share the downloads of package managers
  between the sandboxes of a project.
- [Environment files](environment-files.md): the sandboxes of a project in
  `sandpit.yaml`.
- [Published ports](ports.md): use a server in a sandbox from the host, or
  from your computer.
- [Display](display.md): give a sandbox a virtual screen.
- [Dev containers](devcontainers.md): make a sandbox with the
  `devcontainer.json` file of a project.
- [Editors](editors.md): open a sandbox in VS Code, Cursor, Zed or a similar
  editor, and use SSH.
- [Agent status and notifications](agent-status.md): see which agent needs
  you, and wait for an agent in a script.
- [Conversation history](history.md): read and continue a conversation after
  its sandbox is gone.
- [Tokens, cost and budgets](usage.md): see what the agents use, and set a
  limit.
- [Terminal dashboard](tui.md): use `sandpit tui`.
- [Desktop app](desktop.md): install and use the app.

Control the network and the credentials:

- [Network policy](network-policy.md): presets, rules, approvals and the
  policy log.
- [Credentials](credentials.md): API keys, OAuth logins, custom secrets and
  SSH keys.
- [MCP servers](mcp.md): give an agent MCP servers, and keep their
  credentials on the host.

Select and change the agent:

- [Agents](agents.md): the built-in agents, their logins, and an agent of
  your own with one YAML file.
- [Local models](local-models.md): use an agent with a model on your
  computer, for example with Ollama.

Change what is in a sandbox:

- [Templates](templates.md): the images of the sandboxes, your own images
  and the registry mirror.
- [Kits](kits.md): add tools, rules and credentials to a sandbox.
- [Skills](skills.md): give skills to the agents.

Run Sandpit for a team:

- [Remote daemons](remote.md): use a daemon on another computer, and move a
  sandbox.
- [Organisation policy](org-policy.md): a signed policy for managed
  computers.
- [Event sinks](event-sinks.md): send the events to a file, syslog,
  OpenTelemetry or HTTP.
- [Driver plug-ins](plugins.md): add a backend.

## Reference

- [CLI reference](cli.md): all the commands and options.
- [Configuration](configuration.md): `settings.yaml` and the file
  locations.
- [Local API](api.md): the REST API, the event stream and the Go SDK.
- [API token scopes](api-scopes.md): the scope that each endpoint needs.
- [SDKs for TypeScript and Python](sdks.md): install and use the SDKs.
- [Status](status.md): what works, which tests exist, and what the first
  release will have.
- [Changelog](../CHANGELOG.md) and [roadmap](../ROADMAP.md).

## Security

- [Security model](security.md): the threat model, the controls and the
  limits.
- [Report a vulnerability](../SECURITY.md).

## Contribute

- [Contributing to Sandpit](../CONTRIBUTING.md): the quick start, the
  repository map and the rules.
- [Build Sandpit](dev/building.md): the programs, the make targets and the
  generated code.
- [Test Sandpit](dev/testing.md): unit tests, end-to-end tests, fuzz
  targets and benchmarks.
- [Tools and dependencies](dev/dependencies.md): what each task needs, and
  the rules for a new dependency.
- [Develop on macOS](dev/macos.md) and
  [Develop for Windows](dev/windows.md).
- [Continuous integration](dev/ci.md): the workflows and their variables.
- [Write documentation](dev/writing.md): the writing rules.
- [Release Sandpit](dev/releasing.md): the steps and the files of a
  release.

Design documents:

- [Sandpit internals](design/internals.md): the decisions that connect the
  packages.
- [Benchmarks](design/benchmark.md): the method and the results.
- [Windows spike](design/windows-spike.md): the checks for the openvmm
  backend.

To get help, read [Get help](../SUPPORT.md).
