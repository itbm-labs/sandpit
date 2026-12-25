# Package caches

This page explains how to share the downloads of package managers between
sandboxes, which sandboxes share them, what the risk is, and how to remove
them.

Each new sandbox has an empty disk, so `npm install` or `cargo build` gets
all packages from the network again. A **package cache** is a folder on the
host that keeps these downloads. The next sandbox of the project uses them
again.

Package caches are off by default. You select them when you create the
sandbox.

## The risk

**A sandbox can write to its package caches.** When a harmful program runs in
one sandbox, it can change a package or a build result in the cache. The next
sandbox that uses the cache can then run that code. A package cache thus makes
the isolation between the sandboxes that share it weaker. The host does not
run the files of a cache.

- Use a cache only for sandboxes that you trust to the same degree.
- Do not use a cache for a sandbox that examines unknown code.
- Lock files with hashes help, for example `package-lock.json` or `go.sum`.
  They do not protect against each change. For example, the Go build cache
  has compiled code that no lock file covers.
- When you think that a sandbox did something bad, stop the sandboxes of the
  project, and remove the caches. See [Remove caches](#remove-caches).

## Use a cache

```console
$ sandpit create claude ~/src/my-app --cache npm,go
```

Give `--cache` more than one time, or give a list with commas. `sandpit run`
has the same flag.

| Cache | Folders in the sandbox | Sandboxes at the same time |
| --- | --- | --- |
| `npm` | `~/.npm/_cacache` | All |
| `pip` | `~/.cache/pip` | All |
| `uv` | `~/.cache/uv` | All |
| `go` | `~/go/pkg/mod/cache/download` and `~/.cache/go-build` | All |
| `cargo` | `~/.cargo/registry` and `~/.cargo/git` | One |
| `maven` | `~/.m2/repository` | One |
| `gradle` | `~/.gradle/caches` and `~/.gradle/wrapper` | One |

- When the environment of the sandbox moves a folder, for example with
  `CARGO_HOME` or `GOPATH`, Sandpit uses the new path.
- Settings, tokens and installed programs are not in a cache. For example,
  `~/.npmrc`, `~/.cargo/credentials.toml` and `~/.m2/settings.xml` stay on the
  disk of the sandbox.
- For `uv`, Sandpit sets `UV_LINK_MODE=copy` when you do not set it. A hard
  link from the cache to the sandbox disk is not possible.

The package managers Cargo, Maven and Gradle need a lock on their cache, and
such a lock does not work between two sandboxes. So only one running sandbox
at a time can use one of these caches.

When a sandbox cannot have a cache at a start, it starts without the cache
and puts the downloads on its own disk. `sandpit inspect NAME` shows a warning
with the reason. Stop the other sandbox, then stop and start this one to get
the cache.

You cannot change the caches of a sandbox later: `sandpit update` has no flags
for them. Make a new sandbox to change them. A [fork](checkpoints.md#fork-a-sandbox) has the same caches as its
source. A sandbox with [kits](kits.md) cannot have package caches.

In the desktop app, open **Advanced** in the **New sandbox** dialog, and
select the package managers under **Package caches**.

In [`sandpit.yaml`](environment-files.md), use the key `caches`:

```yaml
version: 1
sandboxes:
  web:
    agent: claude
    caches: [npm, go]
```

## Which sandboxes share a cache

By default, the sandboxes of one project share a cache. A project is one of
these:

- A Git repository on the host, with all its linked worktrees.
- A workspace folder that is not a linked worktree.

Sandboxes of different projects never see the same cache in this scope.

`--cache-scope all` shares one cache between all your projects:

```console
$ sandpit create claude ~/src/my-app --cache npm --cache-scope all
```

**A sandbox of one project can then change the packages of each other
project.** Use this scope only when you trust the code of all these projects.
Sandpit shows a warning on such a sandbox. The caches of the scope `all` are
not the same as the caches of the projects.

- A mountless sandbox has no project, so it needs `--cache-scope all`.
- `sandpit.yaml` cannot select the scope `all`.
- When the daemon runs as root, sandboxes whose agents have different users do
  not share a cache.

When the sandboxes of a project use templates with different Linux
distributions, a package that one sandbox built can fail in the other one.
Then use caches only in the sandboxes with the same template.

## See the caches

```console
$ sandpit cache ls
ID                     CACHE   PROJECT              SIZE        SANDBOXES       IN USE   LAST USE
go-4be1c2f09a7d6e35    go      /home/me/src/my-app  412.0 MiB   claude-my-app   yes      2 hours ago
npm-4be1c2f09a7d6e35   npm     /home/me/src/my-app  96.3 MiB    claude-my-app   yes      2 hours ago
```

`sandpit df` shows the size of all package caches together.

A cache is on the disk of the host. The disk limit of a sandbox does not
include it. A cache has no size limit, and Sandpit does not remove it when
you remove the sandbox.

## Remove caches

| Task | Command |
| --- | --- |
| Remove one cache | `sandpit cache rm npm-4be1c2f09a7d6e35` |
| See which caches no sandbox has | `sandpit cache prune --dry-run` |
| Remove the caches that no sandbox has | `sandpit cache prune` |
| Also remove the caches of stopped sandboxes | `sandpit cache prune --all` |
| Remove only the caches with no use in 30 days | `sandpit cache prune --all --filter until=30d` |
| Remove all sandboxes and all package caches | `sandpit reset` |

In the desktop app, open **Settings** > **Daemon**. Under **Disk use**, select
**Clean up** beside **Package caches**. The dialog lists the caches with their
sandboxes. At first, the caches that no sandbox has are selected.

Sandpit does not remove a cache that a running sandbox uses. A sandbox whose
cache you removed gets an empty cache at its next start.

## Limits

- A [move to another computer](remote.md) does not move the package caches.
- The caches are not in a checkpoint. When you restore a checkpoint, the
  caches do not change.
- The registry mirror keeps the layers of container images. It is a different
  cache. See [Templates](templates.md).
