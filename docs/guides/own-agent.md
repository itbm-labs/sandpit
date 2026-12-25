# Use your own agent

This guide shows how to run a command-line agent that Sandpit does not have,
or a changed version of a built-in agent. You write one YAML file. At the
end, `sandpit run my-agent` starts your agent in a sandbox, with its hosts and
its keys.

## Before you start

- Install Sandpit, and check the host with `sandpit doctor`. See
  [Install Sandpit](../install.md).
- Look at [the built-in agents](../agents.md#the-built-in-agents). Your agent
  is possibly there.
- Make sure that the agent runs on Linux and in a terminal.
- Find the hosts that the agent connects to, and the variable that holds its
  API key. The documentation of the agent usually has them.

## Select the base

| Your case | Key in the file |
| --- | --- |
| The agent installs with npm, uv, pip or a script. | `build`: the daemon installs it one time, in a sandbox of its own. |
| You have an image with the agent. | `image` |
| You want a built-in agent with other flags, keys or instructions. | `extends` |

## Steps

1. Write the file `my-agent.yaml`. This example installs an agent from npm:

   ```yaml
   version: 1
   name: my-agent
   description: The agent of my team
   build:
     install:
       - npm install --global my-agent@1.2.3
   command: [my-agent]
   permission_flags: [--no-prompts]
   prompt: [my-agent, --print, "{prompt}"]
   services: [anthropic]
   hosts: ["api.anthropic.com:443"]
   ```

   `prompt` is the command for one task with no terminal. Without it,
   `sandpit run --prompt` does not work for the agent.

   Write a fixed version, for example `my-agent@1.2.3`. The daemon makes the
   template again only when a line changes. For a complete file of a real
   agent, see [aider.yaml](../../examples/agents/aider.yaml).

2. Add the file, and read what the agent gets:

   ```console
   $ sandpit agent add ./my-agent.yaml
   Agent:        my-agent
   Description:  The agent of my team
   ...
   Credentials:  anthropic
   Hosts:        api.anthropic.com:443
   A sandbox of the agent can use these credentials at the hosts of each service. The keys stay on the host.
   Added the agent my-agent.
   No credential for anthropic is set. To set one, run: sandpit secret set anthropic
   To start the agent, go to the folder of a project and run: sandpit run my-agent
   ```

3. Set the key. The agent gets a placeholder, and the gateway writes the real
   key into the requests:

   ```console
   $ sandpit secret set anthropic
   ```

   For a service that is not in
   [the list](../credentials.md#built-in-services), make a custom secret. Add
   its host to `hosts` in the file:

   ```console
   $ sandpit secret set-custom my-model --host api.example.com --env MY_MODEL_KEY
   ```

4. Go to your project, and start the agent:

   ```console
   $ cd ~/src/my-app
   $ sandpit run my-agent
   ```

   The first start makes the template, so it takes more time.

## Check the result

1. Look at the source and the state of the template:

   ```console
   $ sandpit agent ls
   AGENT          SOURCE       VERSION   SETTING           NEWEST   CHECKED   TEMPLATE
   antigravity    built-in     1.6.4     pinned            -        -         build at first use
   ...
   my-agent       agent file   -         custom template   -        -         ready
   ```

2. Check that the sandbox can reach the host of the model:

   ```console
   $ sandpit policy check https://api.anthropic.com --sandbox my-agent-my-app
   ```

   The first line must start with `ALLOW`. With a key, the last line says that
   the proxy decrypts TLS for this host.

3. Give the agent a small task. Then look for blocked hosts:

   ```console
   $ sandpit policy log --summary --decision deny --sandbox my-agent-my-app
   ```

## Change the agent

Correct the file, and add it again with `--replace`:

```console
$ sandpit agent add ./my-agent.yaml --replace
```

A sandbox keeps the values that it was made with. To use the new values,
remove the sandbox, and run the agent again.

## When it does not work

| What you see | What to do |
| --- | --- |
| `the agent file ... is not valid` | The message has the line, the column and the permitted values. Correct the file, and add it again. |
| `the agent my-agent has an agent file` | Add `--replace` to replace the file. |
| The build fails | The error shows the last lines of the output and the path of the log. A line can need a host that the policy blocks. Add the host to `build.hosts`. |
| The agent asks for a login | Compare the variable that the agent reads with the variables of the service. Set another name with `--env` of `sandpit secret set-custom`. |
| The agent asks if you trust the folder | Give the answer in the file. See [Files and workspace trust](../agents.md#files-and-workspace-trust). |
| A connection fails | The agent needs one more host. See [Find and allow a blocked host](network-rules.md#find-and-allow-a-blocked-host). Then write the host into `hosts`. |

Read an agent file from the internet before you add it. It gives an agent
hosts and credentials. See
[An agent file from the internet](../agents.md#an-agent-file-from-the-internet).

## More information

- [Your own agents](../agents.md#your-own-agents): all keys of the file.
- [Make a custom template](../templates.md#make-a-custom-template): an image
  with more tools, for each agent.
- [A model server for your own agent](../agents.md#a-model-server-for-your-own-agent):
  use a model on your computer.
