# Skills

This page explains how to give skills to the agents in your sandboxes with
`sandpit skill`: the sources, the scopes, the places of the skills in a
sandbox, updates and the limits.

A **skill** is a folder with the file `SKILL.md`. The file has instructions
for an agent. The other files of the folder, for example scripts, are for
these instructions. The format is the open
[Agent Skills](https://agentskills.io) format, which many agents read.

Sandpit keeps its own copy of each skill that you add. A sandbox gets the
copy, and cannot change it.

There are two other ways to give skills to an agent:

- To share the skills that you already have in your home folder, see
  [Share your configuration of an agent](agents.md#share-your-configuration-of-an-agent).
- To give a skill together with tools and network rules, use a
  [kit](kits.md) that has the capability `agent-skill@1`.

> An agent follows the text of a skill, and can run its scripts. Add only
> the skills of authors that you trust. Read `SKILL.md` first.

## Add a skill

The source is a folder on your computer, or the URL of a Git repository:

```sh
sandpit skill add ./skills/release-notes
sandpit skill add https://github.com/acme/skills --path skills/pdf --ref v1.2
```

The command shows the source, the commit, the license, the description and
the number of files. To see them and add nothing, use `--dry-run`.

```text
Skill:        pdf
Description:  Read and write PDF files.
Source:       skills/pdf of https://github.com/acme/skills
Commit:       4f0c1b7a9d2e6c3b5a8f7e1d0c9b8a7f6e5d4c3b
License:      Apache-2.0
Files:        6 (18.4 KiB)
```

- When the source has more than one skill, the command lists them. Name one
  with `--path`, or add them all with `--all`.
- The name of the skill comes from `SKILL.md`. A name has 1 to 64 lower-case
  letters, digits and single hyphens. To give another name, use `--name`.
- The license comes from `SKILL.md`, or from the license file of the skill.
  Sandpit does not check it.
- When the scope has a skill with the same name, the command stops. To
  replace the skill, use `--replace`.

A sandbox gets the skill at its next start.

### Git sources

`--ref` is a branch, a tag or a full commit. Without it, Sandpit uses the
default branch. You can also write the ref and the path in the URL:
`https://github.com/acme/skills#ref=v1.2&path=skills/pdf`.

Sandpit keeps the full commit of the source. The skill stays at this commit
until you update it.

The `sandpit` command runs `git` on your computer, with your own logins, so a
private repository works. It accepts only `https://` and `ssh://` URLs. A URL
must not hold a password. The command runs no hook of the repository, and gets
no submodule and no LFS file.

### Scopes

| Command | The sandboxes that get the skill |
| --- | --- |
| `sandpit skill add SOURCE` | All sandboxes (the scope `user`). |
| `sandpit skill add SOURCE --project` | The sandboxes of the current folder and of the folders in it (the scope `project`). |
| `sandpit skill add SOURCE --workspace DIR` | The sandboxes of the folder `DIR` and of the folders in it. |

With `--agent AGENT`, only the sandboxes of that agent get the skill. You can
give the flag more than one time.

When two skills have the same name, the skill of the project wins. With the
configuration of an agent shared, your own skill in your home folder wins, and
the sandbox shows a warning.

On a [remote daemon](remote.md), a folder source is on your computer, and
`--workspace` is a folder of the server.

## The place of the skills in a sandbox

Sandpit puts each skill in the folder where the agent looks for skills. The
paths start at the home folder of the sandbox:

| Agent | Folder |
| --- | --- |
| `claude` | `.claude/skills` |
| `codex` | `.agents/skills` |
| `gemini` | `.gemini/skills` |
| `copilot` | `.copilot/skills` |
| `opencode` | `.config/opencode/skills` |
| `kiro` | `.kiro/skills` |
| `docker-agent` | `.agents/skills` |
| `antigravity` | `.gemini/antigravity-cli/skills` |
| `cursor` | `.cursor/skills` |
| `droid` | `.factory/skills` |
| `goose` | `.config/goose/skills` |
| `grok` | `.grok/skills` |
| `pi` | `.pi/agent/skills` |

An agent of an [agent file](agents.md) that extends a built-in agent uses the
folder of that agent.

- Each skill is a link to a read-only copy at `/run/sandpit-config`. The agent
  cannot change the skill.
- A skill that the sandbox already has under the same name wins.
- `sandpit template save` leaves the skills out of the template.
- The agent `shell` and a sandbox with a workload kit get no skills.

## List, update and remove skills

```sh
sandpit skill ls
sandpit skill update
sandpit skill update pdf --dry-run
sandpit skill rm pdf
```

- `skill ls` shows the scope, the agents, the license, the commit and the
  source of each skill. `--json` also shows the digest of the files.
- `skill update` reads the sources again. For a branch or a tag, it gets the
  present commit, and shows the old and the new one. It also tells when the
  license changed. A skill with a full commit as its ref does not change.
- `skill rm` removes the copy of Sandpit. For a skill of a project, also give
  `--project` or `--workspace`.

A sandbox that runs keeps its skills until its next start.

## Limits

- A skill has at most 2000 files and 64 MiB. A file has at most 16 MiB.
- A folder such as `.git`, and a file with a usual name of a login or a key,
  for example `.env`, stay out. A note names each such file.
- A link in a skill must lead to a file in the skill.
- A sandbox gets at most 128 MiB of skills and shared configuration.

## API

`GET /v1/skills`, `POST /v1/skills` and `DELETE /v1/skills/{skill}` list, add
and remove skills. A change needs a token with the `admin` scope. See
[Local API](api.md#skills).
