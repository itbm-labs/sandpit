# An agent in a CI job

`agent.yml` is a GitHub Actions workflow. It gives a task to Claude Code in a
sandbox with no terminal, and keeps the changes as a patch. Use it for tasks
such as "add tests for the parser".

- The agent works in review mode. It sees the files of the repository, but its
  changes stay in the sandbox.
- The API key goes to the Sandpit daemon on the runner. The agent gets only a
  placeholder.
- The agent can connect only to the hosts that the network policy allows.
  Approvals are off by default, so an unattended run never waits for a person.
- The job has no write access to the repository. A person examines the patch
  and applies it.

## Use the workflow

1. Copy `agent.yml` to the folder `.github/workflows` of your repository.
2. Set `SANDPIT_REF` to a commit of Sandpit that you examined. Sandpit has no
   release yet, so the job builds it from source.
3. Add the secret `ANTHROPIC_API_KEY` in the settings of the repository.
4. Start the workflow:

   ```console
   $ gh workflow run agent.yml -f task="Add tests for the date parser."
   ```

5. When the run is complete, download the patch and examine it:

   ```console
   $ gh run download --name agent-patch
   $ git apply --stat agent.patch
   ```

6. Apply the patch:

   ```console
   $ git apply agent.patch
   ```

Do not give the text of an issue or of a pull request of another person to the
agent as its task. That text can have instructions for the agent, and the agent
can read all files of the repository.

## Use another agent or another CI system

The important commands are the same on each Linux computer. For Codex, use its
command `exec` in place of `-p`:

```console
$ sandpit secret set openai --value-stdin < key.txt
$ sandpit run codex ~/src/my-app --no-input --name agent --mode review -- exec "Fix the lint errors." < /dev/null
$ sandpit diff agent > agent.patch
$ sandpit rm -f agent
```

The options of an agent come after `--`. See the documentation of the agent for
its option for a run with no terminal. `sandpit run` gives the exit code of the
agent. With `--no-input`, it never asks a question.
