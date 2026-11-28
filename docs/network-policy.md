# Network policy

This page explains how Sandpit controls the network traffic of a sandbox:
the presets, the rule syntax, the scopes, the order of the rules, DNS
filtering, host services, approvals, decision hooks and the policy log.

## How a connection goes out

Each sandbox has one virtual network card. Its only peer is the gateway on
the host. The agent cannot change this from inside the sandbox, because the
network path is outside the sandbox.

For each connection, the gateway does these steps:

1. It finds the host name. When the program uses the proxy settings
   (`HTTP_PROXY` and `HTTPS_PROXY`), the gateway reads the `CONNECT` line or
   the URL. On the transparent path, it reads the TLS SNI or the HTTP `Host`
   header. If it finds neither, it uses the DNS answers that it gave to the
   sandbox.
2. It asks the policy engine for a decision.
3. For an allowed connection, it resolves the host name on the host and
   connects to the result. It never uses the address that the guest chose.
   It checks each address against the
   [blocked ranges](#private-addresses-and-cidr-rules).
4. It decrypts TLS only for hosts that have an HTTP rule or a credential
   binding. All other TLS stays end to end between the guest and the server.
5. It writes a record to the [policy log](#policy-log).

Containers that the agent starts in the sandbox use the same path.

The gateway blocks all UDP traffic except DNS, and all ICMP. QUIC clients
then use TCP. `ping` does not work in a sandbox.

## The policy file

The policy is in `~/.config/sandpit/policy.yaml`. If the file does not
exist, the policy is the `balanced` preset with no rules.

```yaml
# ~/.config/sandpit/policy.yaml
default: balanced            # allow-all | balanced | deny-all
rules:
  - allow: network
    hosts: ["api.anthropic.com", "*.npmjs.org", "registry.npmjs.org"]
  - allow: network
    hosts: ["10.1.2.3:22", "192.168.50.0/24:5432"]
  - deny: network
    hosts: ["telemetry.example.com"]
  - allow: http                # narrows a network allow
    hosts: ["api.github.com"]
    methods: [GET]
    sandbox: my-sandbox
```

The `sandpit policy allow`, `deny` and `rm` commands change this file. You
can also edit the file. After you edit it, tell the daemon to read it again:

```console
$ systemctl --user reload sandpitd
```

If the file has an error, the daemon keeps the old policy. The error message
gives the line of the problem. Until you correct the file, the commands that
change the rules fail, and so does `sandpit rm`, because it removes the rules
of the sandbox.

When a command changes the rules, the daemon writes the file again with its
own comment at the top. It does not keep your comments.

## Presets

The `default` key selects the preset.

| Preset | Hosts that the sandbox can reach |
| --- | --- |
| `allow-all` | All public hosts, except the hosts of deny rules. |
| `balanced` | The hosts of the preset rules and of your allow rules. This is the default. |
| `deny-all` | Only the hosts of your allow rules and of the agent rules. |

In all presets, deny rules win, and the
[blocked ranges](#private-addresses-and-cidr-rules) stay blocked.

### The balanced preset

The `balanced` preset is a versioned file in the Sandpit repository
(`internal/policy/presets/balanced.yaml`). It allows these groups of hosts,
mostly on port 443:

- Model provider APIs, for example `api.anthropic.com`, `api.openai.com`
  and `generativelanguage.googleapis.com`.
- Package registries, for example npm, PyPI, the Go module proxy, crates.io,
  RubyGems and Maven Central.
- Code hosts: GitHub, GitLab, Bitbucket and Codeberg.
- Container registries, for example Docker Hub, GitHub Container Registry
  and Quay.
- OS package mirrors for Debian, Ubuntu and Alpine, on ports 80 and 443.

The preset does not open SSH. It also does not open hosts that accept
uploads of any data, such as paste sites and generic object storage. Each
preset rule has the ID `balanced:<name>`, for example `balanced:github`.

To see the preset rules and the preset version, list the rules with the
preset included. See [Rules in the API](api.md#policy).

### Agent rules

Each agent has default rules for its own API, for example
`api.anthropic.com:443` for Claude Code. These rules come from the adapter
of the agent or from the labels of its template. They apply only to the
sandboxes of that agent, also with `deny-all`. The daemon does not write
them to the policy file.

## Rules

A rule has these keys:

| Key | Value |
| --- | --- |
| `allow` or `deny` | The rule kind: `network` or `http`. |
| `hosts` | A list of [host patterns](#host-patterns). |
| `methods` | HTTP methods, for `http` rules only. Empty or `ANY` means all methods. |
| `paths` | HTTP path patterns that start with `/`, for `http` rules only. Empty means all paths. |
| `sandbox` | The sandbox name. Empty means all sandboxes. |
| `id` | Optional. A rule with no ID gets `r-` and 8 hex digits. The ID stays the same for the same rule. |

### Add and remove rules with the CLI

1. Allow a host for all sandboxes:

   ```console
   $ sandpit policy allow network api.stripe.com
   ```

2. Deny a host for one sandbox:

   ```console
   $ sandpit policy deny network telemetry.example.com --sandbox claude-my-app
   ```

3. List the rules with their IDs:

   ```console
   $ sandpit policy ls
   ```

4. Remove a rule by its ID:

   ```console
   $ sandpit policy rm r-1a2b3c4d
   ```

A new rule has an effect at once, also for connections that start later in
a running sandbox. The daemon refuses a rule with the opposite decision for
the same kind, hosts and scope as an existing rule. Remove the old rule
first.

`sandpit policy rm --sandbox NAME` removes all your rules of one sandbox.
`sandpit policy reset` removes all your rules and the approval rules, global
and for each sandbox, and sets the `balanced` preset.

### Host patterns

| Pattern | Matches |
| --- | --- |
| `example.com` | The host `example.com` on all ports. It does not match subdomains. |
| `example.com:443` | The host `example.com` on port 443 only. |
| `*.example.com` | One subdomain level, for example `a.example.com`. It does not match `example.com` or `a.b.example.com`. |
| `**.example.com` | Subdomains at all levels. It does not match `example.com`. |
| `**` | All host names and all public IP addresses. It never opens a private address or `host.sandpit.internal`. |
| `1.2.3.4`, `1.2.3.4:22` | One IPv4 address. |
| `2001:db8::1`, `[2001:db8::1]:22` | One IPv6 address. |
| `10.0.0.0/8`, `192.168.50.0/24:5432` | An IPv4 range (CIDR). |
| `2001:db8::/32`, `[2001:db8::/32]:443` | An IPv6 range (CIDR). |
| `host.sandpit.internal:8080` | Port 8080 on the host. See [Host services](#host-services). |

Each pattern can have a port. Sandpit compares host names in lower case,
with no trailing dot. It compares internationalised names in their ASCII
(punycode) form.

To allow a domain and its subdomains, give both patterns:
`["example.com", "**.example.com"]`.

### Scopes

A rule is global or it applies to one sandbox.

- A rule with no `sandbox` key (the CLI with no `--sandbox` option) applies
  to all sandboxes.
- A rule with `sandbox: NAME` (the CLI with `--sandbox NAME`) applies only
  to that sandbox.
- `sandpit rm NAME` removes the rules of that sandbox.

### Order of the rules

The policy engine uses this sequence for each connection:

1. Organisation rules that are locked (phase 4). Local rules cannot widen
   them.
2. Deny rules. A deny rule that matches always wins, whatever its scope or
   how specific it is.
3. The blocked ranges: private, loopback, link-local and metadata
   addresses, unless an IP or CIDR rule allows the address.
4. Network allow rules. HTTP rules can then narrow an allowed host to some
   methods and paths.
5. [Decision hooks](#decision-hooks), when no rule matched.
6. The default of the preset. With approvals on, the gateway
   [asks you](#approvals) in place of the default deny.

When more than one allow rule matches, the most specific pattern makes the
decision. For the same pattern, a sandbox rule comes before a global rule.
The policy log shows the ID of the rule that made each decision.

## Private addresses and CIDR rules

The gateway blocks these addresses:

- loopback, for example `127.0.0.1` and `::1`, and the name `localhost`,
- private ranges (RFC 1918 and RFC 4193), for example `10.0.0.0/8` and
  `192.168.0.0/16`,
- link-local and carrier-grade NAT ranges,
- cloud metadata addresses, such as `169.254.169.254` and `fd00:ec2::254`,
- unspecified, multicast, broadcast, documentation and benchmark ranges,
- IPv4-mapped IPv6 forms of all these addresses.

Only an IP or CIDR rule can open a blocked address. A host name rule cannot
open it. No rule can open the name `localhost` or the addresses of the
sandbox network. To reach a service on the host, use
[host services](#host-services). For example, if `internal.example.com` resolves to `10.1.2.3`, the
rule `internal.example.com` does not open it. This also stops DNS rebinding
attacks through an allowed host name.

To reach a database on your private network:

```console
$ sandpit policy allow network 192.168.50.0/24:5432 --sandbox claude-my-app
```

## HTTP method and path rules

An `http` rule narrows a host that a network rule allows. It cannot open a
host that no network rule allows.

```yaml
rules:
  # The agent can only read from the GitHub API.
  - allow: http
    hosts: ["api.github.com"]
    methods: [GET, HEAD]
  # The agent can push only to one repository over HTTPS.
  - allow: http
    hosts: ["github.com"]
    paths: ["/my-org/my-app.git/**"]
  # No uploads to a paste site, also if a network rule allows it.
  - deny: http
    hosts: ["paste.example.com"]
    methods: [POST, PUT]
```

- When an `allow: http` rule applies to a host, each request to that host
  must match one `allow: http` rule. The gateway blocks other requests with
  the rule ID `builtin:http-not-allowed`.
- A `deny: http` rule blocks the requests that it matches. Other requests to
  the host follow the other rules.
- In `paths`, `*` matches one path segment and `**` matches all depths.

To add an HTTP rule with the CLI, use `http` as the kind. Give `--method`
and `--path` one or more times:

```console
$ sandpit policy allow http api.github.com --method GET --method HEAD --sandbox claude-my-app
$ sandpit policy deny http paste.example.com --method POST --method PUT
```

For a host with an HTTP rule, the gateway decrypts TLS with the Sandpit CA.
The guest trusts this CA. A program that pins its certificates, or that has
its own trust store, can fail on such a host. See
[Troubleshooting](troubleshooting.md#tls-errors-on-intercepted-hosts).

## DNS filtering

The gateway answers all DNS queries of the sandbox.

- With `balanced` and `deny-all`, the gateway resolves only names that an
  allow rule can match, on any port. For other names, it answers
  `NXDOMAIN`. DNS then cannot carry data to other domains.
- With approvals on, the gateway resolves all names, so that it can ask you
  about the connection that follows.
- With `allow-all`, the gateway resolves all names, except names of deny
  rules for all ports.
- The gateway returns only IPv4 (A) records, because the sandbox has no IPv6
  route. An AAAA query gets an empty answer.
- `gateway.sandpit.internal` resolves to `192.168.127.1`, and
  `host.sandpit.internal` resolves to `192.168.127.254`.

## Host services

`host.sandpit.internal:PORT` in the sandbox reaches `localhost:PORT` on the
host. A rule must allow each port.

1. Start the service on the host, for example a development server on port
   8080.
2. Allow the port for one sandbox:

   ```console
   $ sandpit policy allow network host.sandpit.internal:8080 --sandbox claude-my-app
   ```

3. In the sandbox, use `http://host.sandpit.internal:8080`.

Only a rule that names `host.sandpit.internal` opens a host service. The
pattern `**` does not open it.

## Other sandboxes

Each sandbox has its own gateway. There is no network route from one
sandbox to another sandbox.

## Approvals

With approvals on, the gateway holds a connection that no rule matches and
asks you to decide. The question replaces the default deny of the preset.
Approvals are off by default. Keep them off for unattended runs.

1. Turn on approvals in `~/.config/sandpit/settings.yaml`:

   ```yaml
   approvals:
     enabled: true
     timeout: 30s
   ```

2. Tell the daemon to read the settings again:

   ```console
   $ systemctl --user reload sandpitd
   ```

3. List the connections that wait:

   ```console
   $ sandpit approvals
   ```

4. Allow or deny a connection by its ID:

   ```console
   $ sandpit approve ID
   $ sandpit deny ID
   ```

`sandpit approvals --follow` shows new requests when they come.
`sandpit approve` and `sandpit deny` have a `--scope` option:

| Scope | Effect |
| --- | --- |
| `once` | Allows or blocks this connection only. This is the default. |
| `sandbox` | Also adds a rule for the sandbox. |
| `always` | Also adds a global rule. |

- With no answer before the timeout, the decision is deny.
- The gateway joins the requests for the same sandbox, host and port into
  one approval.
- A sandbox can have at most 5 approvals that wait. The gateway denies new
  requests above this limit.
- An approval shows a warning when the scope is wide, for example for a
  wildcard.
- The rules that an approval adds have the source `approval` in the policy
  file.

## Decision hooks

A decision hook is an executable or an HTTP endpoint that decides about a
connection when no rule matches. The policy engine calls it before it asks
you and before the default of the preset. Use it for company rules, for
example in OPA or Cedar.

Add hooks to `~/.config/sandpit/settings.yaml`:

```yaml
decision_hooks:
  - exec: /home/me/bin/policy-hook
    timeout: 2s
  - url: http://127.0.0.1:8181/v1/sandpit
```

The hooks run in sequence. The first hook that gives `allow` or `deny` makes
the decision.

The hook receives this JSON (on stdin for `exec`, as a POST body for `url`):

```json
{"sandbox": "claude-my-app", "host": "api.example.com", "ip": "203.0.113.7", "port": 443, "method": "GET", "path": "/v1/items"}
```

`method` and `path` are present only for a decision about one HTTP request.

The hook returns this JSON (on stdout for `exec`, as the response body for
`url`):

```json
{"decision": "allow", "reason": "approved vendor"}
```

`decision` is `allow`, `deny` or an empty string. An empty string means that
the hook does not decide. A failure, a timeout or bad output also means that
the hook does not decide. The default timeout is 2 seconds.

An example hook in shell:

```sh
#!/bin/sh
# Allow all hosts of example.com. Do not decide about other hosts.
host=$(jq -r .host)
case "$host" in
  example.com|*.example.com) echo '{"decision":"allow","reason":"company domain"}' ;;
  *) echo '{"decision":""}' ;;
esac
```

The rule ID of a hook decision starts with `hook:`.

## Policy log

The daemon writes a record for each network decision.

1. Show the latest records:

   ```console
   $ sandpit policy log
   ```

2. Show the records of one sandbox as they occur:

   ```console
   $ sandpit policy log --follow --sandbox claude-my-app
   ```

3. Show only the denied connections of the last 10 minutes:

   ```console
   $ sandpit policy log --decision deny --since 10m
   ```

Each record has these fields:

| Field | Value |
| --- | --- |
| `time` | The time of the decision. |
| `sandbox` | The sandbox name. |
| `host`, `ip`, `port` | The destination. |
| `path_type` | `forward` (proxy settings), `intercepted` (TLS decrypted), `transparent` (no proxy settings), `tcp` (raw TCP) or `dns`. |
| `decision` | `allow` or `deny`. |
| `rule_id` | The rule that made the decision, or a built-in ID. |
| `reason` | The reason in plain words. |
| `kind` | `network`, or `credential-misuse` for a blocked secret. |
| `bytes_sent`, `bytes_received`, `duration_ms` | The size and the duration of the connection. |
| `method`, `path`, `status` | The HTTP request, for intercepted requests only. |

Built-in rule IDs:

| Rule ID | Meaning |
| --- | --- |
| `builtin:private-address` | The address is in a blocked range. |
| `builtin:gateway` | The destination is an address of the sandbox network. No rule can allow it. |
| `builtin:host-services` | A host service connection with no rule. |
| `builtin:http-not-allowed` | No `allow: http` rule matches the request. |
| `preset:allow-all` | The `allow-all` preset allowed the connection. |
| `preset:default-deny` | No rule matched, and the preset denied the connection. |
| `approval:once` | You allowed this connection one time. |
| `approval:denied` | You denied the connection, or the approval timed out. |
| `hook:<name>` | A decision hook made the decision. |

The log file is `~/.local/state/sandpit/audit.jsonl`, one JSON record on
each line. At 64 MiB, the daemon moves it to `audit.jsonl.1` and starts a
new file. The log never contains header values, request bodies or secrets.

The API gives the same records at `GET /v1/policy/log`, and the event
stream sends a `network.decision` event for each record. See
[API](api.md#events). An OCSF export comes in phase 4.

## Check a decision

`sandpit policy check` gives the decision for a destination without a
connection, and the rule that makes it:

```console
$ sandpit policy check https://api.github.com/user --sandbox claude-my-app
```

The result also tells you if the gateway decrypts TLS for the host. To
check an HTTP rule, give the method, for example `--method POST`.

## Common tasks

| Task | Command or rule |
| --- | --- |
| Git over SSH to GitHub | `sandpit policy allow network github.com:22` |
| A private registry on your network | `sandpit policy allow network 10.0.0.5:5000` |
| Block a telemetry host | `sandpit policy deny network telemetry.example.com` |
| A database on the host | `sandpit policy allow network host.sandpit.internal:5432 --sandbox NAME` |
| Only the model API, nothing else | `default: deny-all` in the policy file |
