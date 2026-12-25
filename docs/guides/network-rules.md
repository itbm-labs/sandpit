# Set network rules

This guide shows how to find a host that the policy blocks, how to allow it,
and how to make the access small. The last part gives a strict setup.

By default, the `balanced` preset allows model APIs, package registries, code
hosts and common downloads. It denies all other hosts.

## Find and allow a blocked host

1. Show what the policy blocked, with the commands that allow it:

   ```console
   $ sandpit policy log --summary --decision deny --since 1h
   COUNT   DECISION   SANDBOX         HOST             PORT   RULE                  LAST       SENT   RECEIVED
   3       deny       claude-my-app   api.stripe.com   443    preset:default-deny   13:34:18   0 B    0 B

   To allow a destination, run one of these commands:
     sandpit policy allow network api.stripe.com:443 --sandbox claude-my-app
   ```

   `sandpit run` shows the same list when you leave the agent.

2. Decide if the agent needs the host. The agent selects the hosts in this
   list, so do not copy each command without a look. Think about who can read
   the data that the agent sends there.

3. Allow the host for this sandbox:

   ```console
   $ sandpit policy allow network api.stripe.com:443 --sandbox claude-my-app
   ```

   The rule has an effect at once. Without `--sandbox`, it is for all
   sandboxes.

4. For a tool with many hosts, look for a group first:

   ```console
   $ sandpit policy groups
   $ sandpit policy allow group playwright --sandbox claude-my-app
   ```

5. Check the decision:

   ```console
   $ sandpit policy check api.stripe.com:443 --sandbox claude-my-app
   ALLOW api.stripe.com:443
   ```

To remove a rule, find its ID with `sandpit policy ls`, then run
`sandpit policy rm ID`.

## Make the access small

An HTTP rule permits only some methods and paths of a host. All other requests
to this host are then blocked. For example, the agent can read from the GitHub
API, and change nothing:

```console
$ sandpit policy allow http api.github.com --method GET --method HEAD --sandbox claude-my-app
```

To limit a sandbox to one repository on GitHub, there is one command:

```console
$ sandpit policy allow github-repo octo-org/octo-app --sandbox claude-my-app
```

The gateway decrypts TLS for a host with an HTTP rule. A program that pins its
certificates can then fail. See
[TLS errors on intercepted hosts](../troubleshooting.md#tls-errors-on-intercepted-hosts).

To block a host in each case, use `deny`. A deny rule wins over all allow
rules:

```console
$ sandpit policy deny network telemetry.example.com
```

## Reach your computer or your network

| Destination | Command |
| --- | --- |
| A server on your computer, port 5432 | `sandpit policy allow network host.sandpit.internal:5432 --sandbox claude-my-app`. In the sandbox, use the name `host.sandpit.internal`. |
| A server in your network | `sandpit policy allow network 192.168.50.10:5432 --sandbox claude-my-app`. A rule with only the name does not open a private address. |

## Answer a question in place of a rule

With approvals on, a connection to an unknown host waits for your answer:

1. Turn on approvals:

   ```console
   $ sandpit policy approvals on --timeout 2m
   ```

2. Leave this command open in a second terminal:

   ```console
   $ sandpit approvals --follow
   ```

3. Press `o` to allow the connection once, `s` to add a rule for the sandbox,
   or `d` to deny it.

With no answer, the connection is denied. Keep approvals off for an agent that
works with nobody there.

## A strict setup

Use this setup for code that you do not trust, or for private code that must
not leave.

1. Deny all hosts that no rule allows. The hosts of the agent itself stay
   open:

   ```console
   $ sandpit policy init --preset deny-all
   ```

2. Permit only your own keys at the model APIs and the code hosts. Set the key
   of the agent first, or log in on the host. An agent cannot log in from a
   sandbox when this setting is on:

   ```console
   $ sandpit secret set anthropic
   $ sandpit settings set credentials.only_injected true
   ```

   Without this setting, a hostile text can give the agent the key of another
   person. The agent can then send your files to the account of that person,
   through a host that you allow.

3. Install the packages first, or allow only the registry that you need:

   ```console
   $ sandpit policy allow network registry.npmjs.org:443 --sandbox claude-my-app
   $ sandpit policy allow http registry.npmjs.org --method GET --method HEAD --sandbox claude-my-app
   ```

   The network rule opens the host, and the HTTP rule permits only downloads.

4. Use [review mode](../workspaces.md#review-mode) or
   [clone mode](../workspaces.md#clone-mode), so that the agent cannot change
   your files.

5. Look at the log after the work:

   ```console
   $ sandpit policy log --summary --sandbox claude-my-app
   ```

The rules cannot stop all data. An agent can send data to each host that you
allow, also to the API of its model. See
[What this does not stop](../network-policy.md#what-this-does-not-stop).

To write the rules of a project into a file, use `network` in
[sandpit.yaml](../environment-files.md#network-rules).

## When it does not work

| What you see | What to do |
| --- | --- |
| `CONNECT tunnel failed, response 403` | The policy blocked the host. Start at [Find and allow a blocked host](#find-and-allow-a-blocked-host). |
| The rule is there, and the log shows `builtin:private-address` | The name resolves to a private address. Add a rule with the address. |
| The log shows `builtin:http-not-allowed` | An HTTP rule narrows this host. Add one more HTTP rule for the method and the path. |
| The log shows `builtin:host-services` | Add a rule for `host.sandpit.internal` with the port. |
| The rule in the log starts with `org-` or `org:` | The policy of your organisation decides. Run `sandpit policy org show`, and ask your administrator. |

## More information

- [Network policy](../network-policy.md): all rules, presets and the log.
- [Security model](../security.md): what the policy protects, and what it does
  not.
