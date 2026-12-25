# Move from Docker Sandboxes

This page is for a person who uses Docker Sandboxes (`sbx`) and wants to use
Sandpit. It maps the commands, the policy, the secrets, the kits and the
environment file. It also lists what has no equal in Sandpit.

We compared the commands with the
[documentation of Docker](https://docs.docker.com/sandboxes/) on
25 December 2026. For the differences between the products, see
[Comparison with other products](comparison.md).

## Before you start

- Sandpit does not read the sandboxes, the secrets or the settings of `sbx`.
  You make each sandbox again.
- The two products can be on the same computer. They use different folders,
  daemons and sandbox names.
- The first release of Sandpit is for Linux. See [Install Sandpit](install.md).

## Move a project

1. Get your work out of the old sandbox. In direct mode, the files are on the
   host already. In clone mode, fetch the commits. For other files, use
   `sbx cp`:

   ```console
   $ git fetch sandbox-my-sandbox
   $ sbx cp my-sandbox:/home/agent/notes.md .
   ```

2. Install Sandpit, and check the host:

   ```console
   $ sandpit setup
   $ sandpit doctor
   ```

3. Give Sandpit your API key, or log in with your account. The values of `sbx`
   stay in its own store, and `sbx` does not show them. So set each secret
   again:

   ```console
   $ sandpit secret set anthropic
   ```

4. Start the agent in the folder of the project:

   ```console
   $ cd ~/src/my-app
   $ sandpit run claude
   ```

5. See which hosts the network policy blocks, and allow those that you need:

   ```console
   $ sandpit policy log --sandbox claude-my-app --decision deny
   $ sandpit policy allow network api.example.com --sandbox claude-my-app
   ```

6. When all works, remove the old sandbox with `sbx rm my-sandbox`.

## What is different

- **No account.** Sandpit has no login and no cloud service.
- **A sandbox keeps running.** After the last session, `sbx` stops a sandbox
  that you did not detach. Sandpit keeps it running until you stop it. To stop
  it automatically, use `--idle-timeout 30m`.
- **`sandpit ls` shows the running sandboxes.** To see all of them, use
  `sandpit ls -a`.
- **`create` uses the current folder.** `sbx create claude` with no path makes a
  mountless sandbox. For this, use `sandpit create claude --mode mountless`.
- **Local MCP servers run in a sandbox.** `sbx` runs the command of a local
  server on the host. Sandpit runs it in a helper sandbox, so the command must
  be in the image of the helper sandbox.
- **SSH keys are off.** `sbx` forwards the SSH agent of the host by default.
  Sandpit forwards only the keys that you name, and asks before each
  signature. See [SSH agent forwarding](credentials.md#ssh-agent-forwarding).
- **TCP only.** Sandpit has no rule for outbound UDP.
- **You can leave the agent.** Press Ctrl-P Ctrl-Q, and the agent keeps
  running. In `sbx`, `--detach-keys` is only for cloud sandboxes.

## Commands

A command that is not in this table has the same name in both programs, for
example `stop`, `exec`, `cp`, `inspect`, `df` and `version`. Some options are
different. The [CLI reference](cli.md) has all of them.

| Docker Sandboxes | Sandpit |
| --- | --- |
| `sbx login`, `sbx logout` | Not necessary. |
| `sbx` with no command | `sandpit tui` |
| `sbx run claude` | `sandpit run claude` |
| `sbx run --name my-sandbox` | `sandpit attach my-sandbox` |
| `sbx run -d claude` | `sandpit run -d claude` |
| `sbx create claude .` | `sandpit create claude` |
| `sbx create --name scratch claude` | `sandpit create claude --name scratch --mode mountless` |
| `sbx ls` | `sandpit ls -a` |
| `sbx rm --all --force` | `sandpit rm --all --force` |
| `sbx prune --filter until=168h` | `sandpit prune --filter until=168h` |
| `sbx diagnose` | `sandpit doctor`. With `--bundle FILE`, it writes a file for a bug report. It sends nothing. |
| `sbx reset` | `sandpit reset`. It keeps the secrets and the templates. With `--all`, it removes everything. |
| `sbx setup ssh`, `sbx setup ssh remove` | `sandpit editor setup`, `sandpit editor remove` |
| `sbx port unpublish my-sandbox 3000:8080` | `sandpit port rm my-sandbox 3000` |
| `sbx template save my-sandbox my-image:1` | `sandpit template save --stop my-sandbox my-image:1`. Sandpit saves only a stopped sandbox. `--stop` stops it, and starts it again after the save. |
| `sbx template save --output FILE` | `sandpit template save` as above, then `sandpit template export my-image:1 -o FILE` |
| `sbx volume ls`, `sbx volume rm` | `sandpit kit volumes ls`, `sandpit kit volumes rm` |
| `sbx skills add`, `ls`, `rm`, `update` | `sandpit skill add`, `ls`, `rm`, `update` |
| `sbx skills import` | `--agent-config` gives a sandbox a copy of your own skills and instructions. |
| `sbx move my-sandbox --to cloud` | `sandpit move my-sandbox HOST` moves it to another computer of yours. See [Remote daemons](remote.md). |

## Options of run and create

These options have the same name in both programs: `--name`, `--cpus`,
`--memory`, `--template`, `--publish`, `--env`, `--env-file`, `--workdir`,
`--pull`, `--rm`, `--deny-network`, `--detach-keys`, `--model` and
`--provider`.

| Docker Sandboxes | Sandpit |
| --- | --- |
| `-m 8g` | `--memory 8GiB` |
| `-t IMAGE` | `--template IMAGE` |
| `--clone` | `--mode clone` |
| `~/docs:ro` as an extra workspace | `--mount ~/docs:/home/agent/docs:ro` |
| `--kit REF --kit-arg level=strict` | `--kit REF,level=strict` |
| `--static-mcp none` | `--no-mcp` |
| `--static-mcp NAME` | `sandpit mcp enable NAME --sandbox my-sandbox` |
| `-- ARGS` | `-- ARGS` |

## Clone mode

| Docker Sandboxes | Sandpit |
| --- | --- |
| The remote `sandbox-<name>` in your repository | The remote `sandpit-<name>` |
| The source repository at `/run/sandbox/source` | The same path. |
| `git fetch sandbox-my-sandbox` | `git fetch sandpit-my-sandbox` |

See [Clone mode](workspaces.md#clone-mode). For a review of each change before
it goes to your files, Sandpit also has a
[review mode](workspaces.md#review-mode).

## Network policy

Both products have the presets `allow-all`, `balanced` and `deny-all`. The
lists of hosts in the `balanced` presets are not equal.

| Docker Sandboxes | Sandpit |
| --- | --- |
| `sbx policy init balanced` | `sandpit policy init --preset balanced` |
| `sbx policy allow network HOST` | `sandpit policy allow network HOST` |
| `sbx policy allow network HOST --method GET --path '/v1/**'` | `sandpit policy allow network HOST`, then `sandpit policy allow http HOST --method GET --path '/v1/**'` |
| `sbx policy deny network HOST` | `sandpit policy deny network HOST` |
| `sbx policy ls my-sandbox` | `sandpit policy ls --sandbox my-sandbox` |
| `sbx policy log my-sandbox` | `sandpit policy log --sandbox my-sandbox` |
| `sbx policy check network HOST` | `sandpit policy check HOST` |
| `sbx policy check http URL` | `sandpit policy check URL --method GET` |
| `sbx policy rm network --id ID` | `sandpit policy rm ID` |
| `sbx policy rm network --resource HOST` | Find the ID with `sandpit policy ls`, then use `sandpit policy rm ID`. |
| `sbx policy approval ls` | `sandpit approvals` |
| `sbx policy approval respond` | `sandpit approve ID` or `sandpit deny ID` |
| `sbx policy refresh` | `sandpit policy org reload` |

An HTTP rule of Sandpit narrows a host that a network rule or the preset
allows. It does not open a host. So a rule with a method or a path needs the two
commands of the table. See
[HTTP method and path rules](network-policy.md#http-method-and-path-rules).

An organisation can put a signed policy file on each computer. See
[Organisation policy](org-policy.md).

## Secrets

In both products, the sandbox gets a placeholder and a proxy on the host writes
the real value into the requests.

| Docker Sandboxes | Sandpit |
| --- | --- |
| `sbx secret set anthropic` | `sandpit secret set anthropic` |
| `sbx secret set openai --oauth` | `sandpit secret login openai` |
| `sbx secret set ... --ref op://VAULT/ITEM/FIELD` | `sandpit secret set SERVICE --helper HELPER --key KEY`. See [Credentials](credentials.md). |
| `sbx secret import` | `sandpit secret import` |
| `sbx secret set-custom --name acme --host api.example.com --env ACME_KEY` | `sandpit secret set-custom acme --host api.example.com --env ACME_KEY` |
| `--placeholder TEMPLATE` of a custom secret | `--prefix TEXT`. Sandpit makes the rest of the placeholder. |
| `sbx secret set --registry REGISTRY` | The registry logins of your host user. See [Private images and host credentials](templates.md#private-images-and-host-credentials). |

In Sandpit, a custom secret does not change the network policy. Add `--allow` to
allow its hosts in the same command. To see the names of the built-in
services, use `sandpit secret services`.

## Kits

Sandpit uses kits of version 3 of the Docker Sandbox Kit Specification. It does
not read the kits of version 1 and 2, which have a `spec.yaml` file. To change
such a kit, see
[Migrate a kit from v2 to v3](https://docs.docker.com/sandboxes/kits/migrate/)
in the documentation of Docker. See [Kits](kits.md) for the capability types
that work.

| Docker Sandboxes | Sandpit |
| --- | --- |
| `docker buildx build DIR -f DIR/NAME.yaml -t REF --push` | `sandpit kit push DIR REF` |
| The same command with no `--push` | `sandpit kit build -t REF DIR` |
| `sbx kit pack`, `sbx kit push`, `sbx kit pull` | No equal: these commands are for kits of version 1 and 2. For a kit of version 3, use the commands above and `sandpit kit pull REF`. |
| `sbx kit validate ./DIR`, `sbx kit inspect REF` | `sandpit kit inspect ./DIR`, `sandpit kit inspect REF` |
| `sbx kit sign --key FILE REF` | `sandpit kit push --key FILE DIR REF`. Sandpit signs only with a key. |
| `sbx kit add my-sandbox KIT` | `sandpit recreate my-sandbox --kit REF` changes the kits of a sandbox that has kits. For a sandbox with no kits, make a new sandbox with `--kit`. |
| A mixin kit on a built-in agent | `sandpit run claude --kit REF`. See [Add kits to an agent](kits.md#add-kits-to-an-agent). |

## MCP servers

| Docker Sandboxes | Sandpit |
| --- | --- |
| `sbx mcp add notion --url https://mcp.notion.com/mcp` | `sandpit mcp add notion https://mcp.notion.com/mcp --oauth` |
| `sbx mcp add NAME --command CMD --args ARGS` | `sandpit mcp add NAME -- CMD ARGS` |
| `sbx mcp auth NAME` | `sandpit mcp login NAME` |
| `sbx mcp auth rm NAME` | `sandpit mcp logout NAME` |
| `sbx mcp auth status` | `sandpit mcp ls`, or `sandpit mcp status my-sandbox` |
| `sbx mcp load NAME --sandbox my-sandbox` | `sandpit mcp enable NAME --sandbox my-sandbox` |
| `sbx mcp unload NAME --sandbox my-sandbox` | `sandpit mcp disable NAME --sandbox my-sandbox` |

## The environment file

`sbx` reads `sbxenv.yaml`. Sandpit reads `sandpit.yaml`, and does not read
`sbxenv.yaml`. Write the new file by hand. For example, this `sbxenv.yaml`:

```yaml
schemaVersion: "1"
name: web
agent: claude
workspace:
  path: .
  clone: true
additionalWorkspaces:
  - path: ../docs
    target: /home/agent/docs
    readOnly: true
sandboxOptions:
  cpus: 4
  memory: 8g
env:
  NODE_ENV: development
ports:
  - sandbox: 3000
    host: 8080
```

becomes this `sandpit.yaml`:

```yaml
version: 1
sandboxes:
  web:
    agent: claude
    name: web
    workspace: .
    mode: clone
    mounts:
      - source: ../docs
        target: /home/agent/docs
        read_only: true
    resources:
      cpus: 4
      memory: 8GiB
    env:
      NODE_ENV: development
    ports: ["8080:3000"]
```

See what Sandpit makes of it. This command changes nothing:

```console
$ sandpit env up --dry-run
```

| `sbxenv.yaml` | `sandpit.yaml` |
| --- | --- |
| `schemaVersion: "1"` | `version: 1` |
| One file is one sandbox. | One file has 1 to 16 entries under `sandboxes`. |
| No `workspace` | `mode: mountless`. With no `workspace`, Sandpit uses the folder of the file. |
| `workspace.clone: true` | `mode: clone` |
| `additionalWorkspaces` | `mounts` |
| `sandboxOptions.cpus`, `memory` | `resources.cpus`, `memory` and `disk` |
| `sandboxOptions.template`, `display` | `template`, `display` |
| `kits`, with `source` and `args` | `kits`, with `ref` and `args` |
| `cmd` | `agent_args` |
| `args`, and `--env-arg NAME=VALUE` | `args`, and `--arg NAME=VALUE` |
| `ports`, with `sandbox`, `host` and `hostIP` | `ports: ["HOST_IP:HOST:GUEST"]` |
| `secrets`, with a value, `ref` or `command` | `secrets.require` names a service, and `secrets.custom` defines a custom secret. The file never has a value: `env up` asks for it. |
| `mcp.servers` | `mcp.servers`. Each sandbox can select its servers with its own `mcp` key. Approve each server with `sandpit mcp approve NAME --sandbox my-sandbox`. |
| `lifecycle` | Not possible: the file cannot run a command on the host. The lines of `setup` run in the sandbox. |

| Docker Sandboxes | Sandpit |
| --- | --- |
| `sbx env run` | `sandpit env up`, then `sandpit attach web` |
| `sbx env create` | `sandpit env up` |
| `sbx env plan` | `sandpit env up --dry-run` |
| `sbx env exec CMD` | `sandpit env exec web CMD` |
| `sbx env rm` | `sandpit env down --rm` |

See [Environment files](environment-files.md) for all keys.

## Host names for SSH and editors

| Docker Sandboxes | Sandpit |
| --- | --- |
| `ssh my-sandbox.sbx` | `ssh my-sandbox.sandpit` |
| `sbx setup ssh` | `sandpit editor setup` |
| No command | `sandpit editor open my-sandbox` opens the sandbox in your editor. |

Change the host names in your editor settings and scripts. See
[Editors](editors.md).

## In the sandbox

- The variables `IS_SANDBOX=1` and `SANDBOX_NAME` have the same meaning in
  both products.
- The user is `agent`, and it has `sudo`.
- With the default template, the sandbox has its own Docker Engine. On the
  gVisor backend, Docker has limits. See
  [Troubleshooting](troubleshooting.md).

## What has no equal in Sandpit

- Cloud sandboxes, with their triggers, schedules, time to live, volumes and
  web console.
- Inference credits of Docker, and the service that manages the policy of an
  organisation. Sandpit has a signed policy file for this.
- GPU and USB devices in the sandbox: `--gpu`, and the keys `gpu` and `usb` of
  `sandboxOptions`.
- Rules for outbound UDP, and rules for the query of a URL.
- The Devin agent. You can write an agent file for it. See
  [Your own agents](agents.md#your-own-agents).
- Commands on the host from the environment file, and the keys `entrypoint`,
  `bindings` and `registries` of that file.
- Kits that you add to a sandbox that exists.
- Other host names for SSH (`sbx setup ssh --alias`), and the managed profiles
  for desktop apps (`sbx setup ssh --auto-create`).

Docker and Docker Sandboxes are trademarks of Docker, Inc. Sandpit is not part
of Docker, Inc. and Docker, Inc. does not support it.
