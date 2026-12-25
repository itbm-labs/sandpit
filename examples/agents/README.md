# Example agent files

An agent file adds an agent of your own to Sandpit, or changes a built-in
agent. You do not write Go code, and you do not build an image yourself.

| File | What it shows |
|---|---|
| [aider.yaml](aider.yaml) | A new agent: Sandpit installs it, starts it with its flags, and gives it its hosts, its keys and a settings file |
| [claude-review.yaml](claude-review.yaml) | An agent that extends a built-in agent: other permission flags, fewer keys, and instructions for the agent |

To add an agent from a file, and to start it in the current folder:

```console
$ sandpit agent add examples/agents/aider.yaml
$ sandpit run aider
```

`sandpit agent show aider` prints what the agent can do. `sandpit agent rm
aider` removes it.

For a description of each key, see
[Your own agents](../../docs/agents.md#your-own-agents). The
[JSON schema](../../docs/schemas/agent.schema.json) gives completion and
checks in your editor.
