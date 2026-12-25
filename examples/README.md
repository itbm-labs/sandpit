# Examples

Each folder is one small example. Copy a folder, and change it for your
project.

| Folder | What it shows |
| --- | --- |
| [web-project](web-project/README.md) | A `sandpit.yaml` for a web project: a published port, a database service, network rules and a secret. |
| [custom-template](custom-template/README.md) | A template with more tools, for all agents. |
| [agents](agents/README.md) | Two agent files: a new agent, and a built-in agent with other settings. |
| [kits](kits/README.md) | Two kits: a workload with an argument, and a mixin that adds one command. |
| [python-sdk](python-sdk/README.md) | A Python program that runs a command on a folder in a new sandbox, and lists the changes. |
| [ci-agent](ci-agent/README.md) | A GitHub Actions job that gives a task to an agent with no terminal, and keeps the changes as a patch. |

Install Sandpit before you start. See [Install](../docs/install.md).

The tests of the repository read these files with the parsers of Sandpit,
and check each `sandpit` command in them.
