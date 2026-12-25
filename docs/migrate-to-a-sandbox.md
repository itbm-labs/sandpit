# Move your agent into a sandbox

This page is for a person who runs a coding agent directly on the computer, in
a Git worktree or in a dev container. It tells how to move the work into a
Sandpit sandbox.

Install Sandpit first, and check the host with `sandpit doctor`. See
[Install Sandpit](install.md). For the differences between the ways to run an
agent, see [Comparison with other products](comparison.md).

## What changes for the agent

| | On the host | In a sandbox |
| --- | --- | --- |
| Files | The agent can read and change all your files. | The agent sees the project folder, and the folders that you add. |
| Programs | The agent uses the tools of your computer. | The agent uses the tools of the [template](templates.md). |
| Credentials | The agent can read your keys and logins. | Most keys stay on the host. The gateway writes them into the requests. See [Credentials](credentials.md). |
| Network | The agent can connect to each host. | The [network policy](network-policy.md) allows known hosts, and denies the others. |
| Servers of the agent | You open `localhost`. | You publish a port. See [Published ports](ports.md). |
| Permission prompts | The agent asks before it does an action. | The agent works with no question. With `--ask`, it keeps its prompts. |

The agent can still change or delete the files of your project. To examine each
change first, use [review mode](workspaces.md#review-mode).

## From an agent on the host

1. Give Sandpit your API key. Sandpit looks in the variables of your shell, in
   the files of Codex and OpenCode, and in the login of the GitHub CLI. It shows
   what it found, and asks before it stores a key:

   ```console
   $ sandpit secret import
   ```

   To use your account in place of a key, log in on the host. For example, for
   Claude Code:

   ```console
   $ sandpit secret login anthropic
   ```

2. Go to your project, and start the agent:

   ```console
   $ cd ~/src/my-app
   $ sandpit run claude
   ```

3. Give a prompt or the options of the agent after `--`. An agent that runs
   already cannot get them, so end it first:

   ```console
   $ sandpit run claude -- "explain this project"
   ```

4. Press Ctrl-P Ctrl-Q to leave the agent. It keeps running. To go back, use
   the same `sandpit run` command.

To give the sandbox what it does not have:

- **Your instructions, skills and commands of the agent.** Add
  `--agent-config`. The sandbox gets a copy that it cannot change. It never
  gets your logins.
- **Another folder.** Add `--mount ~/src/docs:/home/agent/docs:ro`. Do not add
  your home folder: it has your keys.
- **An environment variable.** Add `--env NODE_ENV=development`, or
  `--env-file FILE`. The agent can read these values. For a key, use a
  [custom secret](credentials.md#custom-secrets).
- **A database or another server on your computer.** See
  [Host services](network-policy.md#host-services).
- **A host that the policy blocks.** See the blocked hosts, and allow the one
  that you need:

  ```console
  $ sandpit policy log --sandbox claude-my-app --decision deny
  $ sandpit policy allow network api.example.com --sandbox claude-my-app
  ```

- **Dependencies that you installed on the host.** A folder such as
  `node_modules` can have programs for another system. With
  `--shadow node_modules`, the sandbox gets a folder of its own. Then install
  the dependencies in the sandbox.

## From a Git worktree

Sandpit makes the worktree and the branch, and starts a sandbox for it:

```console
$ sandpit run claude --worktree feature-x
```

You can also use a worktree that you made yourself. Run Sandpit in its folder:

```console
$ cd ~/src/my-app-feature-x
$ sandpit run claude
```

- Each worktree has its own sandbox. So agents in two worktrees do not use the
  same ports, processes or databases.
- A new worktree does not have the files that Git ignores, for example `.env`.
  To copy such a file, add `--include .env`.
- Two worktrees use one Git repository on the host. To keep the commits of
  the agent out of it until you fetch them, use
  [clone mode](workspaces.md#clone-mode).

See [Make a worktree for a parallel agent](workspaces.md#make-a-worktree-for-a-parallel-agent).

## From a dev container

Sandpit can make a sandbox from the `devcontainer.json` file of the project:

```console
$ sandpit run claude --devcontainer
```

It uses the image or the Dockerfile, the variables, the ports and the commands
of the file. It shows the keys that it does not use, for example `features`.
All commands run in the sandbox. Sandpit never runs `initializeCommand`, because
this command is for the host.

In `sandpit.yaml`, the key `devcontainer: true` does the same.

For full control, write the files of Sandpit by hand. The image goes into a
Dockerfile, and all other values go into `sandpit.yaml`. For example, this
`devcontainer.json`:

```json
{
  "image": "mcr.microsoft.com/devcontainers/javascript-node:22",
  "features": { "ghcr.io/devcontainers/features/git-lfs:1": {} },
  "forwardPorts": [3000],
  "containerEnv": { "NODE_ENV": "development" },
  "mounts": [
    "source=node_modules,target=${containerWorkspaceFolder}/node_modules,type=volume"
  ],
  "hostRequirements": { "cpus": 4, "memory": "8gb" },
  "postCreateCommand": "npm ci"
}
```

becomes two files.

1. Write a Dockerfile that starts from a base template of Sandpit. The template
   of this example has Node.js, Python and Docker Engine, so you add only what
   is missing. For Go, Java, Rust or a browser, start from `base:1`. A feature
   becomes one or more `RUN` lines:

   ```dockerfile
   FROM ghcr.io/itbm-labs/sandpit/base:1-docker

   USER root
   RUN apt-get update \
    && apt-get install -y --no-install-recommends git-lfs \
    && rm -rf /var/lib/apt/lists/*
   USER agent
   WORKDIR /home/agent/workspace
   ```

2. Build the template. The build runs in a sandbox, so it needs no Docker on
   your computer:

   ```console
   $ sandpit template build -t my-app-tools:1 .
   ```

3. Write `sandpit.yaml` in the folder of the project:

   ```yaml
   version: 1
   sandboxes:
     app:
       agent: shell
       template: my-app-tools:1
       resources:
         cpus: 4
         memory: 8GiB
       env:
         NODE_ENV: development
       shadows: [node_modules]
       ports: ["3000:3000"]
       setup:
         - npm ci
   ```

4. See the plan. This command changes nothing:

   ```console
   $ sandpit env up --dry-run
   ```

5. Make the sandbox, and connect to it:

   ```console
   $ sandpit env up
   $ sandpit exec -it shell-my-app -- bash
   ```

The template of this example has no agent, so the entry uses the agent `shell`.
To put your tools under each agent, set the image as the base of the agent
templates. See [Use another base template](templates.md#use-another-base-template).

### Keys of devcontainer.json

| `devcontainer.json` | Sandpit |
| --- | --- |
| `image`, `build.dockerfile` | A [custom template](templates.md#make-a-custom-template), and the key `template`. |
| `build.args`, `build.target` | `sandpit template build --build-arg NAME=VALUE --target STAGE` |
| `features` | `RUN` lines in the Dockerfile, or a [mixin kit](kits.md#add-kits-to-an-agent) with the key `kits`. |
| `containerEnv`, `remoteEnv` | `env`. For a `${localEnv:NAME}` value, use an [argument](environment-files.md#arguments) or `sandpit.local.yaml`. For a key, use `secrets`. |
| `forwardPorts`, `appPort` | `ports: ["3000:3000"]`, on `127.0.0.1` of the host. |
| `mounts` with `type=bind` | `mounts` |
| `mounts` with `type=volume` | `shadows` for a folder of the project. The disk of the sandbox keeps all other folders. |
| `workspaceFolder`, `workspaceMount` | Not necessary. The project has the same path in the sandbox as on the host. |
| `onCreateCommand`, `updateContentCommand`, `postCreateCommand` | `setup`. The lines run one time, in the sandbox. |
| `postStartCommand`, `postAttachCommand` | No equal in `sandpit.yaml`. `sandpit run --devcontainer` runs `postStartCommand` at each start. |
| `initializeCommand` | No equal. The file cannot run a command on the host. |
| `remoteUser`, `containerUser` | The user is always `agent`, with `sudo`. |
| `hostRequirements` | `resources`. There is no GPU. |
| `runArgs`, `privileged`, `capAdd`, `securityOpt` | No equal. |
| `dockerComposeFile` | `--devcontainer` refuses such a file. Run `docker compose up` in the sandbox. On gVisor, Docker has limits. |
| `customizations` | Install the extensions in your editor after `sandpit editor open`. See [Editors](editors.md). |

### Use your editor

An editor opens a dev container itself. For a sandbox, use this command:

```console
$ sandpit editor open shell-my-app
```

The editor connects through SSH, and shows the files of the sandbox. See
[Editors](editors.md).

## Correct problems

- **A command is missing in the sandbox.** Install it with `sudo apt-get
  install`. To keep it for each new sandbox, put it into a template.
- **The network is blocked.** Read `sandpit policy log`, and allow the host.
- **Files have the wrong owner, or the sandbox does not start.** See
  [Troubleshooting](troubleshooting.md).
