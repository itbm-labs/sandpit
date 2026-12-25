# Dev containers

This page explains how to make a sandbox with the `devcontainer.json` file
of a project. [Dev containers](https://containers.dev) are a standard that
editors and CI services use to describe a development environment. When a
project has such a file, the agent can use the same image and the same
tools as the team. The page tells what a sandbox gets of the file, which
keys have no effect, and why.

## Start an agent with the dev container of a project

1. Go to the folder of the project. The file is
   `.devcontainer/devcontainer.json`, `.devcontainer.json` or
   `.devcontainer/<folder>/devcontainer.json`.

2. Run the agent with `--devcontainer`:

   ```console
   $ cd ~/src/my-app
   $ sandpit run claude --devcontainer
   Using the dev container /home/me/src/my-app/.devcontainer/devcontainer.json.
   Variables: GOFLAGS
   Ignored: initializeCommand: it is a command for the host, and Sandpit runs no command of the file on the host.
   Creating the sandbox for the agent claude...
   Published the port 127.0.0.1:8080.
   claude-my-app: Running setup line 1 of 1
   ```

When the project has more than one file, give the path:
`--devcontainer=.devcontainer/api/devcontainer.json`. Write the `=`.

The next `sandpit run claude --devcontainer` uses the same sandbox. When
the file changed after the create, run tells you so. To use the new file,
remove the sandbox with `sandpit rm NAME` and run the command again.

In an [environment file](environment-files.md), use the key
`devcontainer`:

```yaml
version: 1
sandboxes:
  dev:
    agent: claude
    devcontainer: true
```

`true` looks for the file in the workspace. A text is the path of the file.
The values of the entry win: a variable in `env`, a port in `ports`. The
lines of `setup` run after the commands of the dev container. An entry
cannot have `devcontainer` and `template`.

## What a sandbox gets

| Key | Effect |
| --- | --- |
| `image` | The base image of the sandbox. The daemon pulls it and adds the agent to it. |
| `build.dockerfile`, `build.context`, `build.target`, `build.args` (and the old `dockerFile` and `context`) | Sandpit builds the image in a builder sandbox. See [The build](#the-build). |
| `containerEnv`, `remoteEnv` | Environment variables of the sandbox. |
| `remoteUser`, `containerUser` | The agent gets the groups of this user, and a copy of the files in its home folder. The agent itself always runs as the user `agent`. |
| `forwardPorts`, `appPort` | Published ports on `127.0.0.1`. |
| `mounts` | A bind mount of a folder in the workspace. A volume in the workspace, for example `node_modules`, becomes a folder on the disk of the sandbox. |
| `onCreateCommand`, `updateContentCommand`, `postCreateCommand` | Run one time in the sandbox, in this order. |
| `postStartCommand` | Runs in the sandbox each time `sandpit run --devcontainer` starts it. `sandpit env up` runs it one time, after the create. |

The file can have comments and commas at the end of a list. These
variables work: `${localWorkspaceFolder}`, `${containerWorkspaceFolder}`,
their `Basename` forms, `${devcontainerId}`, and `${containerEnv:NAME}` for
a variable of `containerEnv`.

When a command fails, the sandbox stays. Correct the cause and run the
command again. Sandpit continues with the command that failed. The commands
of an object run one after the other, not at the same time.

## The build

For a Dockerfile, Sandpit makes a builder sandbox, builds the image there
and sends it to the daemon. The host needs no Docker. The network policy
must allow the registries of the `FROM` images. The name of the image is
`sandpit.invalid/devcontainer/<folder>:<hash>`. The hash comes from the
Dockerfile, the arguments and the target.

The next sandbox uses the same image. A change of another file in the build
context does not start a new build. To build again, remove the image with
`sandpit template rm`.

The builder gets the build context only when the Dockerfile can read it,
for example with `COPY`.

## Keys that have no effect

`sandpit run` shows each key of the file that has no effect, with the
reason. `sandpit env up` shows them in the plan.

| Key | Reason |
| --- | --- |
| `initializeCommand` | It is a command for the host. Sandpit never runs a command of the file on the host. |
| `${localEnv:NAME}` | Sandpit does not read the variables of the host, because they can have secrets. The default value of `${localEnv:NAME:default}` works. Give a value with `--env`, or set a [secret](credentials.md). |
| `mounts` of folders outside the workspace | The file cannot share more of the host. Share a folder yourself with `--mount`. |
| `mounts` of `docker.sock` | A sandbox never gets the Docker Engine of the host. The base template `docker` has one in the sandbox. |
| `features` | Sandpit does not install features yet. Add the tools to the Dockerfile, or install them in `postCreateCommand`. |
| `runArgs`, `privileged`, `capAdd`, `securityOpt` | A sandbox is not a container of the host, and it does not give a program more rights on the host. |
| `workspaceFolder`, `workspaceMount` | The workspace has the same path in the sandbox as on the host. |
| `hostRequirements` | Use `--cpus`, `--memory` and `--disk`. |
| `customizations`, `portsAttributes` | Settings of an editor. |
| `postAttachCommand` | A sandbox runs no command at an attach. |

A file with `dockerComposeFile` is an error. Use `--template docker`, and
run `docker compose` in the sandbox.

## Security

The file is in the workspace, so an agent in direct mode can change it. For
this reason, nothing in the file has an effect outside the sandbox:

- No command of the file runs on the host.
- No variable of the host goes into the sandbox.
- The file, the Dockerfile, the build context and each bind mount must be
  in the workspace, after the symbolic links.
- A port gets only the loopback address of the host.
- In the modes `clone` and `review`, and with `--worktree`, the sandbox
  gets no bind mounts of the file, because they go around the mode.

The network policy and the credential rules of the sandbox are the same as
for each other sandbox. For `sandpit env up`, the content of the file and of
its Dockerfile is a part of the
[trust question](environment-files.md#trust-and-the-plan). For
`sandpit run --devcontainer`, the option is your decision to use the file.

The image comes from the file. When your organization needs
[signed images](org-policy.md), the rules count for this image too.

## Limits

| Item | Limit |
| --- | --- |
| Size of `devcontainer.json` and of the Dockerfile | 256 KiB each |
| Lifecycle commands | 16, each at most 4 KiB |
| Ports | 32 |
| Variables | 128, and 64 in an environment file |
| Daemon on a remote host | `--devcontainer` does not work, because the workspace is on the server. Run the command on the server. |
