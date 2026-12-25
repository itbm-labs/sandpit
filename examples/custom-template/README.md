# A template with more tools

A template is the image of a sandbox. This example starts from the default
base template, which has the tools that each agent needs and Docker Engine. It
adds two tools: Graphviz and ShellCheck. Change the `Dockerfile` to add the
tools of your project.

[Templates](../../docs/templates.md) explains the rules for a custom template,
and the labels that tell Sandpit how to start an agent.

## Build the template and use it

1. Go to this folder.
2. Build the template. The build runs in a sandbox, so you do not need
   Docker on your computer:

   ```console
   $ sandpit template build -t team-tools:1 .
   ```

   You can also build it with Docker, and give the image to Sandpit in a
   file:

   ```console
   $ docker build -t team-tools:1 .
   $ docker save -o /tmp/team-tools.tar team-tools:1
   $ sandpit template pull docker-archive:/tmp/team-tools.tar
   ```

3. Start a shell in a sandbox of the template:

   ```console
   $ sandpit run shell --template team-tools:1
   ```

The file `sandpit.yaml` in this folder makes the same sandbox with
`sandpit env up`. Its `setup` lines check that the tools are there.

## Use the tools with each agent

The template of Claude Code, Codex and the other agents starts from a base
template. Sandpit makes it on your computer. To give the tools to all agents,
use your template as the base:

1. Push the image to a registry that your computer can read:

   ```console
   $ docker tag team-tools:1 registry.example.com/team/tools:1
   $ docker push registry.example.com/team/tools:1
   ```

2. Set it in `~/.config/sandpit/settings.yaml`:

   ```yaml
   templates:
     base_image: registry.example.com/team/tools:1
   ```

3. Start an agent. Sandpit makes the template of the agent again, on your
   image:

   ```console
   $ sandpit run claude
   ```
