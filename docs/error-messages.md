# Error messages

This page lists the messages that you can see first, with their causes. To
find a message, search this page for its first words. In the tables, `...`
stands for a part that changes, for example a name, a path or a host.

Most errors have a second line that starts with `Hint:`. The hint has the
command for your sandbox, so do that step first. When the hint does not
help, use this page. [Troubleshooting](troubleshooting.md) has the longer
procedures, and [Exit codes of the CLI](troubleshooting.md#exit-codes-of-the-cli)
has the exit codes.

## The daemon and the CLI

| Message | What it means | What to do |
| --- | --- | --- |
| `cannot connect to the Sandpit daemon at` | No daemon answers at this address. | Run `sandpit daemon start`. See [The CLI cannot connect to the daemon](troubleshooting.md#the-cli-cannot-connect-to-the-daemon). |
| `sandpitd stopped at start:` | The daemon found an error and stopped. The text after the colon is the cause. | Correct the cause. For more lines, run `sandpit daemon logs --tail 20`. |
| `runs, but it did not answer within` | The daemon process hangs. | Run `sandpit daemon restart`. The sandboxes keep running. |
| `no daemon of root runs, and Sandpit does not start one for a command with sudo` | You used `sudo`. Your sandboxes belong to the daemon of your user. | Run the command without `sudo`. |
| `another sandpitd (PID ...) uses the data folder` | A second daemon of your user has another runtime folder. | Set `SANDPIT_RUNTIME_DIR` to the folder in the message, or stop that daemon. |
| `the connection to the daemon closed, and the daemon did not answer again within` | The daemon stopped while you used a session. The sandbox can still run. | Run `sandpit daemon start`, then `sandpit attach NAME`. |
| `the connection closed before the end of the answer` | The daemon stopped while it did the work of a command. | Run `sandpit daemon logs --tail 20` to see the cause. Then run `sandpit daemon start`, and the command again. |
| `the daemon does not support this command or one of its options, because it is older than this CLI:` | You updated Sandpit, and the old daemon still runs. | Run `sandpit daemon restart`. See [The daemon is older than the CLI](troubleshooting.md#the-daemon-is-older-than-the-cli). |
| `a newer version of Sandpit (...) used the data folder` | You installed an earlier version. It cannot read the data folder. | Install the version in the message, or a later one. See [The daemon refuses the data folder of a newer version](troubleshooting.md#the-daemon-refuses-the-data-folder-of-a-newer-version). |
| `the daemon cannot read the state file, so it does not change it` | The state file of a sandbox has damage, or a newer version wrote it. | See [The state file cannot be read](troubleshooting.md#the-state-file-cannot-be-read). |
| `the daemon did not accept the settings file` | `settings.yaml` has an error. The daemon keeps its earlier settings. | Run `sandpit settings edit`, and correct the file. See [Configuration](configuration.md). |
| `the settings file ... still has an error:` | You closed the editor of `sandpit settings edit` with no change, and the file has an error. | Run the command again, and correct the file. |
| `cannot read the settings file:` | Your user has no access to `settings.yaml`, for example after a command with `sudo`. | Run the command of the hint. It corrects the owner and the mode of the file. |
| `this command needs a confirmation:` | The command asks a question, but it has no terminal. | Check the effect, then run the command of the hint. It has the option that answers the question. |
| `launchd did not stop the daemon within` | On macOS, the daemon did not end after a stop. | Run `sandpit daemon restart`. The sandboxes keep running. |
| `macOS runs Sandpit.app from a temporary folder` | You opened the app in the disk image or in the Downloads folder. | Drag `Sandpit.app` to the Applications folder. Start it from there, then install the service again. See [Start the daemon at login](desktop.md#start-the-daemon-at-login). |
| `is not available in this version of Sandpit.` | The agent, the service or the option is in the list, but it does not work yet. | Use another one. See [A command says that a feature is not available](troubleshooting.md#a-command-says-that-a-feature-is-not-available). |

## The host and the backends

| Message | What it means | What to do |
| --- | --- | --- |
| `cannot use the ... backend:` | The check of the backend failed. The text after the colon is the cause. | Find the cause in this table. `sandpit doctor` shows all the checks. |
| `is not found; rootless gVisor needs it` | `newuidmap` or `newgidmap` is not installed. | Install the package `uidmap` or `shadow-utils`. See [newuidmap or newgidmap fails](troubleshooting.md#newuidmap-or-newgidmap-fails). |
| `has no subordinate IDs for` | `/etc/subuid` or `/etc/subgid` has no range for your user. | Run the command that `sandpit doctor` shows. See [The user has no subordinate IDs](troubleshooting.md#the-user-has-no-subordinate-ids). |
| `AppArmor stops user namespaces for users without root` | Ubuntu 23.10 and later restrict user namespaces. | Install the AppArmor profile of Sandpit. See [User namespaces are blocked](troubleshooting.md#user-namespaces-are-blocked). |
| `does not exist, so this host cannot run microVMs` | The host has no `/dev/kvm`. The virtualisation of the processor is off, or the host is a VM without nested virtualisation. | Turn on virtualisation, or use the gVisor backend. See [The libkrun backend does not work](troubleshooting.md#the-libkrun-backend-does-not-work). |
| `cannot open ... for reading and writing:` | Your user has no access to `/dev/kvm`. | Add your user to the group `kvm`. Then log out and log in again. |
| `the ... backend needs Linux` | This backend does not work on macOS or Windows. | Leave out `--backend`. Sandpit then selects the backend of the host. |
| `the sandbox cannot have ... of memory; the host has` | The value of `--memory` is larger than the memory of the host. | Give a smaller value. |
| `the disk of the host is full` | The disk with the data folder has no free space. | Run `sandpit df --verbose`, then free some space. See [The disk of the host is full](troubleshooting.md#the-disk-of-the-host-is-full). |

## Make and start a sandbox

| Message | What it means | What to do |
| --- | --- | --- |
| `no sandbox ...` | No sandbox has this name. | Run `sandpit ls --all` to see the names, also of the stopped sandboxes. |
| `sandbox ... is not running` | The command needs a sandbox that runs. | Run `sandpit start NAME`. |
| `sandbox ... exists for the agent ..., not` | The name is in use for a sandbox with another agent. | Give another name with `--name`, or remove the old sandbox. |
| `sandbox ... exists, so these options have no effect:` | This is a warning. `sandpit run` used the sandbox that exists, with its old options. | Use the command of the message, or make a new sandbox with `--name`. |
| `workspace ... is not a folder` | The path is a file, or it does not exist. | Correct the path. The first argument after the agent is the workspace. To give the agent a task, use `--prompt "TASK"`. |
| `sandbox ... did not start:` | The sandbox stopped during its start. The text after the colon is the cause, with the last lines of the log. | Run `sandpit doctor`. For the full log, run `sandpit logs NAME`. |
| `sandbox ... did not start in` | The sandbox was not ready in time. | Start it again. See [The sandbox does not start](troubleshooting.md#the-sandbox-does-not-start). |
| `the workspace ... of sandbox ... does not exist any more` | Someone moved or deleted the folder on the host. | Put the folder back. A remove of the sandbox deletes the work that is only in it. When you do not need this work, remove the sandbox and make it again. |
| `is not on the host, and the reference now names another image` | The template of the sandbox is gone, and its registry has a newer image with the same name. | Do not remove the sandbox first: a remove deletes the work that is only in it. Get the old image with the `sandpit template pull` command of the hint, or save the work with the other command of the hint. |
| `the image with the personal setup of sandbox ... is not on the host` | The image that the daemon made from your [personal setup](personal.md) is gone. The daemon cannot make the same image again. | Save the work first with the command of the hint. A remove of the sandbox deletes the work that is only in it. Then remove the sandbox and make it again. |
| `the mount source ... of sandbox ... does not exist any more` | The workspace or a folder of `--mount` is not on the host now. | Put the folder back. Or remove a folder of `--mount` with the command of the hint. |
| `the sandbox needed more than ..., so the kernel of the host stopped it` | The sandbox used all its memory, and it stopped. Its disk stays. | Run `sandpit update NAME --memory 8GiB`, then start it. See [A sandbox stops at its memory limit](troubleshooting.md#a-sandbox-stops-at-its-memory-limit). |
| `the host had no free memory, so its kernel stopped the sandbox` | The sandbox was below its limit, but the host was not. | Close other programs or stop other sandboxes. Then start the sandbox again. |
| `executable file not found in $PATH` | The image has no such program. The exit code is 127. | Install the program in the sandbox, or use a template that has it. See [Templates](templates.md). |

## Images and agents

| Message | What it means | What to do |
| --- | --- | --- |
| `cannot pull the template` | The daemon cannot get the image. The text after the name is the cause. | See [The template pull fails](troubleshooting.md#the-template-pull-fails). |
| `the repository does not exist, or it needs a login` | The registry did not give the image. | Check the name. For a private image, log in with `docker login`. See [Use private registries](guides/private-registries.md). |
| `the image is for ..., but this host needs` | The image has another processor type. Sandpit does not translate it. | Use an image for the processor of the host, or an image for more than one platform. |
| `the template ... is in use` | A sandbox uses the template, so Sandpit does not remove it. | Remove the sandboxes that use it first. |
| `the agent file ... is not valid` | The YAML file of your agent has an error. | Correct the key that the message names. See [The keys of an agent file](agents.md#the-keys-of-an-agent-file). |
| `cannot start the builder of the agent` | Sandpit makes a template for this agent, and the build cannot start. | Correct the cause after the colon, then run the command again. |
| `the agent ... cannot use another model server` | This agent talks only to its own service. | Use an agent of [Local models](local-models.md). |
| `at ... does not have the model` | The model server answers, but it does not have this model. The message lists its models. | Correct the name, or get the model on the server. See [The check of the server](local-models.md#the-check-of-the-server). |

## The workspace and Git

| Message | What it means | What to do |
| --- | --- | --- |
| `the workspace ... is not in a Git work tree, so clone mode cannot use it` | Clone mode needs a Git repository. | Run `git init` and make a commit, or use `--mode review`. |
| `cannot make the worktree` | `git worktree add` failed. Often the branch is in use in another worktree. | Read the text of Git after the colon. Give another branch name. |
| `sandbox ... has no clone yet` | The sandbox makes its clone at the first start. | Run `sandpit start NAME`. |
| `git clone in sandbox ... failed with exit code` | The clone did not work. The output of Git follows. | Often the image has no `git`. Use a template with `git`. |
| `, and its clone can have commits that are not on the host` | The sandbox stopped, and Sandpit could not save its commits. | Run `sandpit start NAME`, then fetch. See [A fetch from a sandbox in clone mode fails](troubleshooting.md#a-fetch-from-a-sandbox-in-clone-mode-fails). |
| `sandbox ... is in clone mode, and apply works only in review mode` | In clone mode, the work comes as commits. | Run `git fetch sandpit-NAME`, then merge. See [Work with Git](guides/git.md). |
| `Sandpit removed the Git hook` | A program in the sandbox wrote a hook that Git on your host would run. | See the alert with `sandpit guard ls`. See [Git hooks](workspaces.md#git-hooks). |
| `the daemon has no SSH agent to forward` | The daemon does not know the socket of your SSH agent. | See [SSH agent forwarding does not work](troubleshooting.md#ssh-agent-forwarding-does-not-work). |

## The network

These messages are in the output of a program in the sandbox, or in
`sandpit policy log`.

| Message | What it means | What to do |
| --- | --- | --- |
| `Blocked by Sandpit policy` | The gateway stopped a request. The lines `Rule:` and `Reason:` say why. | Run `sandpit policy log --summary --decision deny`. See [Set network rules](guides/network-rules.md). |
| `No rule allows ..., and the ... preset denies all other destinations.` | The host is not in your rules. | If you trust the host, run `sandpit policy allow network HOST`. |
| `The HTTP rules for ... do not allow` | The host is allowed, but not this method or path. | See [HTTP method and path rules](network-policy.md#http-method-and-path-rules). |
| `a private, loopback, link-local or metadata address` | The name points to an address in your own network. A rule with a name does not allow it. | Add a rule for the address. See [Private addresses and CIDR rules](network-policy.md#private-addresses-and-cidr-rules). |
| `the unspecified address, which leads to the host itself` | A program in the sandbox or an MCP server uses `0.0.0.0` or `::`, or a name has this address. No rule can allow it. | For a server on your host, use the name `host.sandpit.internal` in the program, and run `sandpit policy allow network host.sandpit.internal:PORT`. See [Host services](network-policy.md#host-services). For an MCP server on your host, use `127.0.0.1` in its URL and in the rule. For a name, look at the DNS server and the hosts file of your computer: a block list often gives `0.0.0.0`. |
| `Host services need a rule that allows` | A program in the sandbox wants a server on your host. | Run `sandpit policy allow network host.sandpit.internal:PORT`. See [Host services](network-policy.md#host-services). |
| `But a program in the sandbox that connects to this address reaches the sandbox itself.` | This is a warning. Your rule opens a loopback address of the host, such as `127.0.0.1`. | For an MCP server on the host, the rule is correct. For a program in the sandbox, run `sandpit policy allow network host.sandpit.internal:PORT`, and use this name in the program. See [Host services](network-policy.md#host-services). |
| `Sandpit gateway: the request to the upstream server failed:` | The policy allows the request, but the server or the network of the host has an error. | Try the URL on the host. Behind a proxy, see [The template pull fails](troubleshooting.md#the-template-pull-fails). |
| `the host address ... is in use by another program` | A program on the host uses the port that you want to publish. | Stop the program, or use another host port. See [Published ports](ports.md#problems-and-fixes). |

## Credentials

| Message | What it means | What to do |
| --- | --- | --- |
| `credential misuse:` | A program sent a key or its placeholder to a host that is not for this key. | Find the program. See [Misuse blocks](credentials.md#misuse-blocks). |
| `the setting credentials.only_injected lets a request to ... pass only with` | The program used its own key, and Sandpit accepts only the keys in the secret store. | See [The gateway refuses a key that I gave to the sandbox](troubleshooting.md#the-gateway-refuses-a-key-that-i-gave-to-the-sandbox). |
| `is over its rate limit of` | You set a limit for this key, and the sandbox reached it. | Wait, or change the limit. See [A request gets HTTP 429](troubleshooting.md#a-request-gets-http-429). |
| `The OAuth login of service ... has expired, and Sandpit cannot refresh it` | The provider does not accept the login any more. | Run `sandpit secret login SERVICE`. |
| `unknown credential service` | No built-in service has this name. | Run `sandpit services` for the names. For another API, use `sandpit secret set-custom`. |
| `is a variable of the credential service ..., so the sandbox must not get its value` | You gave a real key with `--env`. The sandbox would see it. | Run `sandpit secret set SERVICE`, and leave out the variable. |

## Remote daemons, MCP servers, kits and the organisation policy

| Message | What it means | What to do |
| --- | --- | --- |
| `this request needs the ... scope; the token has the ... scope` | The token of the remote daemon does not permit this command. | Use a token with the scope in the message. See [The daemon refuses a request with 401 or 403](troubleshooting.md#the-daemon-refuses-a-request-with-401-or-403). |
| `is a host folder, and the token has no roots` | The token cannot use folders of the server. | Make a token with `--root` for the folder. See [Run sandboxes on a remote server](guides/remote-server.md). |
| `http is allowed only with an IP address` | An MCP server with a name needs `https`. | Use `https`, or the IP address of the server. See [Add a remote MCP server](mcp.md#add-a-remote-mcp-server). |
| `that no grant covers, and approvals are off` | A kit wants new permissions, and nobody can approve them. | Examine the kit, then run `sandpit kit grant REF`. See [Permissions](kits.md#permissions-grants-and-approvals). |
| `the signature rules need a signature for ..., and no allowed key signed it` | A signature rule of your settings or of your company names this image. | Ask the publisher for a signed image, or correct the key. See [Signatures](configuration.md#signatures). |
| `the organisation policy is not valid or expired, so Sandpit starts no sandbox:` | The signed policy of your company does not work. | Ask your administrator. See [The organisation policy is not valid](troubleshooting.md#the-organisation-policy-is-not-valid). |

When your message is not on this page, search for it in
[Troubleshooting](troubleshooting.md). Then ask in
[Get help](../SUPPORT.md).
