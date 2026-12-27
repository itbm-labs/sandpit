# Network policy

This page explains how Sandpit controls the network traffic of a sandbox:
the presets, the groups of hosts, the rule syntax, the scopes, the order of
the rules, DNS filtering, host services, published ports, the registry
mirror, connection limits, approvals, decision hooks, the organisation
policy, the rules of kits and the policy log.

## How a connection goes out

Each sandbox has one virtual network card. Its only peer is the gateway on
the host. The agent cannot change this from inside the sandbox, because the
network path is outside the sandbox.

For each connection, the gateway does these steps:

1. It finds the host name. When the program uses the proxy settings
   (`HTTP_PROXY` and `HTTPS_PROXY`), the gateway reads the `CONNECT` line or
   the URL. On the transparent path, it reads the TLS SNI or the HTTP `Host`
   header. If it finds neither, it uses the DNS answers that it gave to the
   sandbox. This is the case for protocols such as SSH, MySQL, SMTP and FTP.
2. It asks the policy engine for a decision.
3. For an allowed connection with a host name, it resolves the name on the
   host and connects to the result, not to the address that the guest
   chose. A connection to an IP literal, a connection with no host name, or
   a connection that an IP or CIDR rule allowed by its address goes to that
   address. The gateway checks each address that it connects to against the
   [blocked ranges](#private-addresses-and-cidr-rules) and the IP and CIDR
   deny rules, so a deny rule for a range also blocks a host name that
   resolves into that range. The
   [HTTP rules](#http-method-and-path-rules) of these addresses also apply.
   The gateway keeps the addresses of a name for the requests of one guest
   connection, so each request goes to an address that it checked.
4. It decrypts TLS only for hosts that have an HTTP rule or a credential
   binding, also when the HTTP rule is an IP or CIDR rule for an address of
   the host. All other TLS stays end to end between the guest and the
   server.
5. It writes a record to the [policy log](#policy-log).

Containers that the agent starts in the sandbox use the same path.

In some protocols, the server sends the first bytes, for example in MySQL,
SMTP and FTP. When a program connects and sends nothing for 0.1 seconds, the
gateway connects to the server if a rule or the preset allows the
destination. It then sends the first bytes of the server to the program. If
the program sends the first bytes, the gateway reads the host name from them
and decides as usual.

On a loaded computer, a program can need some seconds for its first bytes.
The gateway waits up to 30 seconds for them when it is connected to the
server, for each connection to port 443 or 80, and for a destination with an
HTTP rule. In other cases, it waits 3 seconds. These are the cases when the
decision needs an approval, when a credential applies, when no rule allows the
destination, and when the server does not answer. After the wait,
the gateway can no longer check a host name in the connection. If the program
then sends TLS or HTTP, the gateway closes the connection, with the rule ID
`builtin:invalid-request`.

The gateway blocks all UDP traffic except DNS, and all ICMP. No rule can
allow it. For a UDP packet, the sandbox gets the ICMP message "port
unreachable", so a program sees the failure at once. QUIC clients then use
TCP. `ping` gets no answer. The first blocked packet to a destination gives a
policy log record. For more packets to the same destination, Sandpit writes
one record each minute at most, with the number of packets in the reason. The
log shows at most 256 destinations each minute for a sandbox.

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
  - allow: group               # the hosts of a common tool
    groups: [playwright]
```

The `sandpit policy allow`, `deny` and `rm` commands change this file. You
can also edit the file. After you edit it, tell the daemon to read it again:

```console
$ sandpit daemon reload
```

If the file has an error, the daemon keeps the old policy, and the command
shows the error with the line of the problem. Until you correct the file, the
commands that change the rules fail, and so does `sandpit rm`, because it
removes the rules of the sandbox.

When a command changes the rules, the daemon writes the file again with its
own comment at the top. It does not keep your comments.

## Presets

The `default` key selects the preset.

| Preset | Hosts that the sandbox can reach |
| --- | --- |
| `allow-all` | All public hosts, except the hosts of deny rules. |
| `balanced` | The hosts of the preset rules and of your allow rules. This is the default. |
| `deny-all` | Only the hosts of your allow rules and of the agent rules. |

[`sandpit setup`](install.md#set-up-sandpit) asks for the preset when the file
names none. To change it later, use `sandpit policy init --preset PRESET`.

In all presets, deny rules win, and the
[blocked ranges](#private-addresses-and-cidr-rules) stay blocked.

### The balanced preset

The `balanced` preset is a versioned file in the Sandpit repository
(`internal/policy/presets/balanced.yaml`). It allows these groups of hosts,
mostly on port 443:

- Model provider APIs, for example `api.anthropic.com`, `api.openai.com`
  and `generativelanguage.googleapis.com`. The rule `balanced:aws-bedrock`
  allows the Amazon Bedrock runtime API (`bedrock-runtime.<region>.amazonaws.com`)
  in the most used regions.
- Package registries, for example npm, PyPI, the Go module proxy, crates.io,
  RubyGems and Maven Central.
- Code hosts: GitHub, GitLab, Bitbucket and Codeberg.
- Container registries, for example Docker Hub, Docker Hardened Images
  (`dhi.io`), GitHub Container Registry and Quay. An image of `dhi.io` needs
  a [login on the host](templates.md#private-images-and-host-credentials).
  On AWS, Docker Hub can send downloads to its own S3 bucket. The
  gateway decrypts the connections to this bucket, and allows only `GET` and
  `HEAD` requests to it.
- Downloads of common toolchains, for example Playwright, Cypress, rustup,
  uv, PyTorch, Deno, Bun, .NET, the JDK, Terraform, `kubectl`, Helm and Nix.
- OS package mirrors for Debian, Ubuntu, Alpine, Fedora, Rocky Linux and
  AlmaLinux, and the package repositories of Docker, PostgreSQL and LLVM.
  The mirrors of Debian, Ubuntu, Alpine, PostgreSQL and LLVM are also open
  on port 80.

The preset does not open SSH. For Git over SSH, add a rule for port 22,
for example `github.com:22`, and turn on SSH agent forwarding for the
sandbox. See [SSH agent forwarding](credentials.md#ssh-agent-forwarding).
Each preset rule has the ID `balanced:<name>`, for example
`balanced:github`.

The preset also does not open hosts that exist to take uploads from each
person. Through such a host, an agent that follows a hostile instruction can
send your files to another person. Examples are paste sites, Amazon S3,
Google Cloud Storage and Hugging Face. The model APIs, the code hosts and the
registries of the preset also take uploads, but only with a key. See
[Keys that are not yours](#keys-that-are-not-yours).
Some tools have their files on such a host. The preset then has one of these
rules:

- **A shared storage host.** Each person can have a bucket on
  `storage.googleapis.com`, so a rule for the full host is not safe. The
  gateway decrypts the connections to this host. It allows only `GET` and
  `HEAD` requests, and only for the buckets of Go, Chrome for Testing,
  Flutter and Dart. A rule of your own for the host has priority over this
  limit.
- **A bucket with its own host name.** The bucket of Docker Hub on S3 has the
  same limit to `GET` and `HEAD` requests.
- **A tool that takes uploads.** The host is not in the preset. It is in a
  [group](#groups-of-hosts), for example `huggingface`, and the group tells
  you about the uploads.

The preset has a version. A new version of Sandpit can change the preset
rules. The daemon uses the preset of its own version.

| Version | Change |
| --- | --- |
| `1` | The first rules. |
| `2` | Adds the rule `balanced:aws-bedrock` for the Amazon Bedrock runtime API. |
| `3` | Adds `cdn.alpinelinux.org` to the rule `balanced:alpine`. New Alpine releases get their packages from this host. |
| `4` | Adds the S3 bucket of Docker Hub, for downloads only (`balanced:docker-hub-s3` and `balanced:docker-hub-s3-read`). Docker Hub sends clients on AWS to this bucket. |
| `5` | Adds the download hosts of common toolchains, for example `balanced:playwright`, `balanced:rustup` and `balanced:dotnet`. Adds the buckets of Go, Chrome for Testing, Flutter and Dart on `storage.googleapis.com`, for downloads only (`balanced:google-storage-read`). Adds `dhi.io`, the registry of the Docker Hardened Images (`balanced:docker-hardened-images`). |

A host pattern cannot have `*` in the middle of a name, so the
`balanced:aws-bedrock` rule names the host of each region. It does not have
the Bedrock control plane (`bedrock.<region>.amazonaws.com`), the FIPS
hosts or other AWS services. To use Bedrock in another region, add a rule
for its runtime host:

```console
$ sandpit policy allow network bedrock-runtime.ap-southeast-3.amazonaws.com:443
```

To see the preset rules and the preset version, run
`sandpit policy ls --preset-rules`. See also
[Rules in the API](api.md#policy).

### Agent rules

Each agent has default rules for its own API, for example
`api.anthropic.com:443` for Claude Code. These rules come from the adapter
of the agent or from the labels of its template. They apply only to the
sandboxes of that agent, also with `deny-all`. The daemon does not write
them to the policy file.

| Agent | Agent rules |
| --- | --- |
| `claude` | `api.anthropic.com:443`, `claude.com:443`, `platform.claude.com:443`, `console.anthropic.com:443` |
| `codex` | `api.openai.com:443`, `auth.openai.com:443`, `chatgpt.com:443` |
| `gemini` | `generativelanguage.googleapis.com:443`, `accounts.google.com:443`, `oauth2.googleapis.com:443`, `cloudcode-pa.googleapis.com:443` |
| `copilot` | `api.github.com:443`, `**.githubcopilot.com:443`, `copilot-proxy.githubusercontent.com:443` |
| `opencode` | `models.opencode.ai:443`, `opencode.ai:443`, and the API hosts of its model providers |
| `kiro` | The hosts of the `kiro` service. See [Kiro CLI](credentials.md#kiro-cli). |
| `docker-agent` | `api.anthropic.com:443`, `api.openai.com:443`, `generativelanguage.googleapis.com:443`, `openrouter.ai:443`, `api.groq.com:443`, `api.mistral.ai:443`, `api.x.ai:443`, `models.dev:443` |
| `antigravity` | `generativelanguage.googleapis.com:443`, `oauth2.googleapis.com:443`, `cloudcode-pa.googleapis.com:443`, `daily-cloudcode-pa.googleapis.com:443` |
| `cursor` | `api2.cursor.sh:443` |
| `droid` | `api.factory.ai:443` |
| `goose` | The API hosts of its model providers, as for `docker-agent` |
| `grok` | `api.x.ai:443` |
| `pi` | `pi.dev:443`, and the API hosts of its model providers |
| `shell` | None |

A sandbox with a [model server](local-models.md) has the rules of this
server in the place of the rules of the model providers.

The rules of `claude`, `codex` and `gemini` include the login and token
hosts of their OAuth provider, so that an
[OAuth login](credentials.md#oauth-logins) works. Codex sends its requests
to `chatgpt.com` with a ChatGPT login. Gemini CLI sends its requests to
`cloudcode-pa.googleapis.com` with a Google login. The rules of `gemini`
do not include other Google hosts. Docker Agent gets its model catalogue
from `models.dev`, and Pi gets its model catalogue from `pi.dev`. The rules
of `antigravity` include the token host and the API hosts of a login with a
Google account. See [Antigravity](agents.md#antigravity). A sandbox keeps the
agent rules of its create. A sandbox that you made with an earlier version
of Sandpit has only the API host, for example `api.anthropic.com:443`. To get
the new rules, make the sandbox again, or add the rules for the sandbox.

`sandpit policy rm` cannot remove an agent rule, because the daemon sets the
agent rules again at each start. To block a host of an agent rule, add a
deny rule for the sandbox, for example
`sandpit policy deny network api.anthropic.com --sandbox my-sandbox`. A deny
rule always wins.

## Groups of hosts

A group is a list of the hosts that a common tool needs. With a group, you
allow the tool with one command, and you do not have to find its hosts.

1. List the groups with their hosts:

   ```console
   $ sandpit policy groups
   ```

2. Allow a group for one sandbox:

   ```console
   $ sandpit policy allow group playwright --sandbox claude-my-app
   ```

| Groups | Tools |
| --- | --- |
| `playwright`, `cypress`, `puppeteer` | Browsers and browser tests |
| `go`, `rust`, `python`, `java`, `android`, `dotnet`, `php`, `ruby`, `dart`, `deno`, `bun`, `nodesource`, `prisma` | Languages, their toolchains and their package registries |
| `pytorch`, `huggingface`, `python-ml` | Machine learning. `python-ml` has the hosts of `pytorch`, `huggingface` and PyPI. |
| `terraform`, `opentofu`, `kubernetes` | Infrastructure tools |
| `github-extra` | GitHub hosts that are not in the `balanced` preset, for example Git LFS and GitHub Pages |
| `docs` | Documentation pages of languages, frameworks and tools |
| `linux-distros`, `nix`, `postgresql`, `llvm` | Package repositories |

- `sandpit policy groups NAME` also shows the web page that names the hosts.
- The policy file stores the name of the group. When a new version of
  Sandpit corrects the hosts of a group, your rule has the new hosts.
- A group can only allow. To block one host of a group, add a deny rule for
  the host. A deny rule always wins. When you allow a group and a deny rule
  blocks some of its hosts, the command shows these hosts.
- A group does not permit uploads to a shared storage host. For example, the
  group `go` allows only downloads from its bucket on
  `storage.googleapis.com`.
- Read the note of a group before you allow it. For example, each person with
  an account can upload data to the hosts of `huggingface`.
- When the policy blocks a host that is in a group, the reason in the policy
  log and the page in the sandbox name the group.

You can also use groups in the policy file (`allow: group`), in
[sandpit.yaml](environment-files.md#network-rules) (`network.groups`)
and in the API. The Kit Specification has no key for groups, so a kit names
its hosts.

## Rules

A rule has these keys:

| Key | Value |
| --- | --- |
| `allow` or `deny` | The rule kind: `network` or `http`. `allow` also has the kind `group`. |
| `hosts` | A list of [host patterns](#host-patterns). A group rule has no hosts. |
| `groups` | A list of [groups](#groups-of-hosts), for `group` rules only. |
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

You can give a URL in place of a host. A network rule uses the host and the
port of the URL. An HTTP rule also uses its path:

```console
$ sandpit policy allow http https://api.github.com/repos/ --method GET
Added rule r-1a2b3c4d: allow http api.github.com:443 methods GET paths /repos/** (global).
Only requests with the method GET and the path /repos/** can now go to api.github.com:443. The gateway blocks other requests, if no other http rule allows them. To allow more requests, add one more http rule.
```

A path of a URL that ends with a slash is for all paths below it. A path with
no slash at the end is for this path only.

A new rule has an effect at once, also for connections that start later in
a running sandbox. The daemon refuses a rule with the opposite decision for
the same kind, hosts and scope as an existing rule. Remove the old rule
first. When the same rule exists already, the command says so and shows its
ID.

Some rules cannot work. The command tells you about them:

- It refuses a rule that allows `localhost`. This name is the sandbox itself.
  For a service on the host, allow `host.sandpit.internal:PORT`.
- It adds the rule and shows a warning when another rule stops its effect,
  for example a deny rule for the same host, or when no network rule allows
  the host of an HTTP rule. The warning has the command that corrects the
  problem.
- It adds the rule and shows a warning when the rule allows a loopback address
  such as `127.0.0.1:9123`. The gateway uses this address on the host, so the
  rule is correct for an MCP server there. But a program in the sandbox that
  connects to the address reaches the sandbox itself. For such a program, allow
  `host.sandpit.internal:PORT`.

To add rules when you make a sandbox, use `--allow-network` and
`--deny-network` of `sandpit run` and `sandpit create`:

```console
$ sandpit run claude --allow-network api.stripe.com:443 --deny-network telemetry.example.com
```

- Each host becomes one network rule of that sandbox, as with `--sandbox`.
  Repeat the option, or separate the hosts with commas.
- The rules are in place before the sandbox starts, so its first connection
  obeys them.
- When a rule is not correct, or when the
  [organisation policy](#organisation-policy) does not allow it, the command
  makes no sandbox.
- For a sandbox that exists, `run` adds the rules that the sandbox does not
  have.

`sandpit policy rm --sandbox NAME` removes all your rules of one sandbox.
`sandpit policy reset` removes all your rules, the approval rules and the env
rules, global and for each sandbox, and sets the `balanced` preset.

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
| `host.sandpit.internal:8080`, `host.docker.internal:8080` | Port 8080 on the host. See [Host services](#host-services). |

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

1. The [organisation policy](#organisation-policy), when the computer has
   one. Local rules cannot widen it.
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

A sandbox with kit network rules uses another sequence. See
[Kit rules](#kit-rules).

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
open it. For example, if `internal.example.com` resolves to `10.1.2.3`, the
rule `internal.example.com` does not open it. This also stops DNS rebinding
attacks through an allowed host name.

No rule can open these destinations:

- the name `localhost`,
- the unspecified addresses `0.0.0.0` and `::`, because a connection to them
  goes to the loopback address of the host. A rule for `0.0.0.0/0` or `::/0`
  opens the other addresses,
- the addresses of the sandbox network.

To reach a service on the host, use [host services](#host-services).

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
  the rule ID `builtin:http-not-allowed`. This is also so when a network rule
  or the preset allows the host.
- A `deny: http` rule blocks the requests that it matches. Other requests to
  the host follow the other rules.
- In `paths`, `*` matches one path segment and `**` matches all depths.
- The hosts of an HTTP rule can be IP or CIDR patterns. Such a rule also
  applies to a request by host name, for each address that the gateway
  resolves for the name and connects to. A request is allowed only when it
  passes the rules for each of these addresses. The address that the guest
  connected to does not count when the gateway connects to the addresses of
  the name.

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

### One repository on GitHub

The `balanced` preset allows GitHub completely. Your token decides which
repositories the agent can change, and the agent can read each public
repository. To let a sandbox use only one repository:

```console
$ sandpit policy allow github-repo octo-org/octo-app --sandbox claude-my-app
```

- In place of `OWNER/NAME`, you can give the URL of the repository, or
  `origin` for the Git remote of the current folder. An agent in direct mode
  can change this remote, so look at the repository that the command prints.
- With `--read-only`, the sandbox can clone and read the repository, and it
  cannot push or change something with the API.
- For more repositories, run the command one time for each of them.
- In `sandpit.yaml`, use
  [`network.github_repos`](environment-files.md#network-rules).

The command adds normal rules, which `sandpit policy ls` shows. To remove
them, use `sandpit policy rm` with their IDs. The rules work with each preset:

| Host | What the sandbox can do |
| --- | --- |
| `github.com` | Clone, fetch and push over HTTPS, Git LFS, the web pages and the releases of the repository |
| `api.github.com`, `uploads.github.com` | The REST API of the repository: the paths `/repos/OWNER/NAME/**` |
| `raw.githubusercontent.com`, `codeload.github.com` | Read the files and the archives of the repository |
| `objects.githubusercontent.com`, `release-assets.githubusercontent.com` | All downloads. GitHub makes a signed URL for each file, and the URL does not name the repository. |

These things do not work with the rules:

- **GraphQL.** Its requests do not name a repository in the path, so a rule
  can only open it for each repository of your token. `gh pr` and `gh issue`
  use GraphQL. Use the REST API in place of them:

  ```console
  $ gh api repos/octo-org/octo-app/pulls -f title="Correct the parser" -f head=fix-parser -f base=main
  ```

  To open GraphQL, add a rule for the path `/graphql` with the method `POST`.
  The agent can then read and change each repository of the token.
- **Git over SSH.** SSH does not show the name of the repository to the
  gateway. Use an `https://` remote.
- **Other paths of the API**, for example `/user`, `/search` and `/gists`. The
  next pages of some lists have URLs such as `/repositories/123/issues`. Add
  a rule for the path with the number of your repository.
- **Downloads from other repositories**, for example a tool from the releases
  of another project. Add the command for that repository with `--read-only`.
- **A renamed repository, and another letter case.** GitHub accepts the old
  name and each letter case, but the rules have only the name that you give.
  Use the present name, in the same form as in the URL of the Git remote.

These things stay open:

- An older `allow: http` rule for one of these hosts. A request needs to match
  only one `allow: http` rule. The command names each such rule, and gives the
  command that removes it.
- The other hosts of GitHub, when a rule or the `allow-all` preset opens them.
  `gist.github.com` takes a push to a gist, and `ssh.github.com` takes Git
  over SSH. `balanced` does not allow these two hosts.
- `ghcr.io` and the other hosts of GitHub Packages. Their paths name an owner
  and a package, not a repository.
- A fork. `POST /repos/OWNER/NAME/forks` is a path of the repository, and it
  makes a repository in another account when your token permits it.

The rules limit the sandbox, and not your token. For a second limit, use a
[fine-grained token](https://docs.github.com/en/authentication/keeping-your-account-and-data-secure/managing-your-personal-access-tokens)
for the same repository.

## Keys that are not yours

The `balanced` preset allows the hosts of many model APIs and code hosts.
A host does not know which program sends a request. It only sees the key of
the request. So a hostile instruction, for example in a web page or in an
issue, can give the agent the key of an attacker. The agent can then send
your files to the account of the attacker, through a host that the policy
allows.

Sandpit writes your key into the requests to a host when you set a secret
for its service. It then also removes the other keys that the service uses.
But for a service with no secret, the request goes out as the sandbox made
it.

To stop this, set `credentials.only_injected`:

```console
$ sandpit settings set credentials.only_injected true
```

The setting works with each preset. It applies at once, but a connection
that is already open and that the gateway does not decrypt keeps its old
rules until it closes. The gateway then decrypts the connections to these
hosts and checks each request:

| Hosts | A request passes when |
| --- | --- |
| The model APIs of the preset, for example `api.anthropic.com`, `api.openai.com`, `api.deepseek.com` and Vertex AI. Also the hosts of GitHub Copilot, Kiro, Hugging Face inference and Azure OpenAI. | The gateway writes your credential into it. |
| The code hosts: `github.com`, `api.github.com`, `uploads.github.com`, `gist.github.com`, `gitlab.com`, `bitbucket.org`, `api.bitbucket.org` and `codeberg.org`. | The gateway writes your credential into it, or it has no credential. So the agent can clone public repositories. |
| The hosts of OAuth logins: `platform.claude.com`, `console.anthropic.com`, `auth.openai.com` and `oauth2.googleapis.com`. | It has no credential, or it renews your login. |

- For a request that passes, the gateway removes each other credential: the
  headers and query parameters of API keys and tokens, presigned URLs, and
  the cookies of a login. The record in the policy log tells you when it
  removed a key.
- The value of such a header, parameter or cookie must be only the
  placeholder, or a scheme and the placeholder, for example
  `Bearer PLACEHOLDER`. In `Basic` credentials, the placeholder must be the
  password, or the user name with no password. The gateway removes a value with
  other text next to the placeholder, because this text can be a key.
- It blocks other requests with the rule ID `builtin:only-injected`. The
  page of the block has the command that sets the secret. When the sandbox
  used a key of its own, you also get an alert of the kind
  `own-credential`.
- An agent cannot log in from a sandbox, because the page of a login can be
  for the account of an attacker. Log in on the host with
  `sandpit secret login SERVICE`.
- For a host with no built-in service, use a
  [custom secret](credentials.md#custom-secrets). Do the same for a host of a
  service that the agent of the sandbox does not use. For example, the
  `shell` agent uses only the `github` service, so a secret for `openai` has
  no effect in its sandbox. The page of the block tells you this.

To let the sandboxes use their own keys with one of these hosts, add the
host to `credentials.own_key_hosts`:

```console
$ sandpit settings set credentials.own_key_hosts api.deepseek.com
```

### What this does not stop

The setting makes one way out much smaller. It does not make an allowed host
safe for secret data:

- **Your own credential.** The agent can still do all that your credential
  allows. With a GitHub token, it can push your code to a public repository
  or make a public gist. Use a token for one repository, and
  [HTTP rules](#http-method-and-path-rules).
- **A key in the body of a request.** The gateway does not look for keys in
  the body. Some services, for example GitLab, also take a token in a field of
  a form. To stop this, do not allow the host, or allow only downloads with an
  [HTTP rule](#http-method-and-path-rules).
- **Hosts that are not in the table.** Package registries and container
  registries also take uploads with a key, for example `npm publish`. For
  these hosts, allow only downloads:

  ```console
  $ sandpit policy allow http registry.npmjs.org --method GET --method HEAD
  ```

  Some tools then lose a function. `npm audit`, for example, sends a `POST`
  request.
- **Requests with no key.** The agent can put data in a path, a query or a
  host name. The owner of an allowed host can read it.
- **Hosts on the same network of servers.** The gateway sees only the TLS
  server name of a connection that it does not decrypt. Some content
  delivery networks let a client name one host in TLS and another one in the
  request.
- **Rules of your own.** A rule for an IP address, or the `allow-all` preset,
  opens ways to these services that have other names.

For work with secret data, use the `deny-all` preset, and allow only the
hosts that the task needs.

## DNS filtering

The gateway answers all DNS queries of the sandbox.

- With `balanced` and `deny-all`, the gateway resolves only names that an
  allow rule can match, on any port. For other names, it answers
  `NXDOMAIN`. DNS then cannot carry data to other domains.
- With approvals on, a name that no allow rule can match gets a placeholder
  address in `198.18.0.0/15`. The gateway does not resolve the name on the
  host. When the guest connects to the placeholder, the gateway asks you,
  and it resolves the name only if you allow the connection. DNS then cannot
  carry data to other domains while approvals are on. The record of such an
  answer has the rule ID `builtin:dns-approvals`, and its `ip` is the
  placeholder.
- If a name resolves only to a loopback address of the host, and an IP rule
  allows that address, the sandbox also gets a placeholder address. A
  loopback address in the sandbox is the sandbox itself. The gateway checks
  the name and the address again for each connection.
- With `allow-all`, the gateway resolves all names, except names of deny
  rules for all ports.
- The gateway gives only IPv4 addresses (A records), because the sandbox has
  no IPv6 route. An AAAA query gets an empty answer.
- The gateway also answers SRV, TXT, MX and CNAME queries for a name that a
  rule or the `allow-all` preset allows. See
  [Other DNS records](#other-dns-records).
- The gateway leaves out the addresses that an IP or CIDR deny rule for all
  ports matches, and the blocked addresses that no IP or CIDR rule allows.
  The guest then connects to another address of the name.
- `gateway.sandpit.internal` resolves to `192.168.127.1`, and
  `host.sandpit.internal` resolves to `192.168.127.254`. The Docker names
  `host.docker.internal` and `gateway.docker.internal` also resolve to
  `192.168.127.254`.

### Other DNS records

Some programs need DNS records other than addresses. For example, a client of
a `mongodb+srv://` URL looks up the SRV record and the TXT record of the
cluster. It then connects to the servers in the SRV record. For such a URL,
allow the cluster and its servers with one rule:

```console
$ sandpit policy allow network "**.abc12.mongodb.net:27017" --sandbox NAME
```

These conditions apply to the SRV, TXT, MX and CNAME records:

- The name of an SRV query starts with a service and a protocol, for example
  `_mongodb._tcp.cluster0.abc12.mongodb.net`. A rule for
  `cluster0.abc12.mongodb.net` also allows this query. A deny rule for the
  complete name still wins. The names in the answer need their own rules.
- For a name that no rule allows, the gateway does not ask the DNS servers of
  the host. With approvals on, the answer is empty, because there is no
  connection to approve. Add a rule for the name.
- One answer has at most 64 records and 16 KiB of text. The gateway leaves out
  names that are not valid host names.
- A sandbox can send 100 of these queries at once, and 10 each second after
  that. For more queries, the answer is `REFUSED`, and the record has the rule
  ID `builtin:dns-limit`. The limit does not apply to addresses.
- HTTPS and SVCB queries get an empty answer. These records can hide the host
  name of a TLS connection, and the policy needs that name. All other types
  also get an empty answer.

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

`host.docker.internal` and `gateway.docker.internal` are other names of
`host.sandpit.internal`. You can use them in a sandbox and in rules, so the
settings of a Docker project work with no change. The service on the host
gets the name that the program in the sandbox uses. In the policy log and in
the messages, the name is `host.sandpit.internal`.

Only a rule that names `host.sandpit.internal` or one of its other names
opens a host service. The rule needs a port. The patterns `**` and
`**.docker.internal` do not open a host service. No rule opens a port that a sandbox
publishes on the host. See
[Published ports of other sandboxes](#published-ports-of-other-sandboxes).

## Other sandboxes

Each sandbox has its own gateway. There is no network route from one
sandbox to another sandbox.

### Published ports of other sandboxes

A [published port](ports.md) leads into a sandbox. So the gateway refuses
a connection to the host address of a published port, with the rule ID
`builtin:published-port`. No allow rule can open it. The check applies to
these destinations:

- `host.sandpit.internal:PORT`, when a sandbox publishes `PORT` on
  `127.0.0.1`, `0.0.0.0` or `::`.
- An IP address or a CIDR range that a rule allows, when the address is
  the host address of a published port.
- A host name. The gateway refuses each address of the name that is the
  host address of a published port. It connects to another address of the
  name, if the name has one.
- Names and addresses that go to the upstream proxy
  (`network.upstream_proxy`).

The check uses the published ports of all sandboxes, also of stopped
sandboxes and of ports in the state `failed`. The host address stays
reserved, so a sandbox cannot reach a host program on that address either.

The gateway writes a record to the [policy log](#policy-log), and the
proxy gives the page of a blocked request. Neither names the sandbox that
publishes the port. `sandpit policy check` does not do this check. It
shows the decision of the rules only.

To reach a server of the sandbox from the sandbox itself, connect to the
guest port on `127.0.0.1`. A connection from one sandbox to a server in
another sandbox is not possible.

## Networks where only the proxy resolves names

With an upstream proxy (`network.upstream_proxy`, or the proxy variables
of the daemon), the gateway resolves each name on the host first. It
checks the addresses, and then sends the name to the proxy. By default, it
refuses a name that the host cannot resolve. A SOCKS proxy gets the same
checks as an HTTP proxy.

The gateway connects to the hosts of `network.no_proxy` and to loopback
addresses, for example an MCP server at `127.0.0.1`, with no proxy. For a
host of `network.no_proxy`, the host of the daemon must then resolve the name
itself, and it must have a route to the address.

In some company networks, only the proxy resolves external names. For such
a network, do these steps:

1. Set the proxy:

   ```console
   $ sandpit settings set network.upstream_proxy http://proxy.example.com:3128
   ```

2. Let the proxy resolve the names:

   ```console
   $ sandpit settings set network.upstream_proxy_resolves true
   ```

3. Add an allow rule for each host that the sandboxes need:

   ```console
   $ sandpit policy allow network api.example.com
   ```

The gateway then sends a name that the host cannot resolve to the proxy,
when one of these conditions is true:

- A network allow rule names the host. The rule can have a wildcard, for
  example `*.example.com`. The rules of a preset, a template, an
  environment file and an approval count too.
- You allowed the connection one time, in an approval.
- The host is in the URL of a remote MCP server, and you approved its
  definition. This is true for the MCP gateway only.

These things do not count, because an agent can then choose the name:

- the `allow-all` preset and a rule for `**`
- the rules of a kit
- a decision hook

The setting has a cost. The gateway does not know the addresses of such a
name, so it cannot do these checks:

- the block of private addresses, which stops DNS rebinding
- the deny rules for an IP address or a CIDR range
- the block of the [published ports](#published-ports-of-other-sandboxes)
  of other sandboxes
- the block of the TLS listener of the Sandpit daemon

The rules of your proxy must do this work. The reason in the
[policy log](#policy-log) tells you that the gateway did not check the
addresses. The setting does not apply when your organisation policy has a
deny rule for an IP address or a CIDR range.

A name that the host can resolve gets all checks, also with this setting.
A program in the sandbox that resolves the name gets a placeholder address
from `198.18.0.0/15`. The gateway keeps the result that the host cannot
resolve a name for one minute.

## Registry mirror

Docker Engine in a sandbox pulls images through the registry mirror of the
gateway at `http://registry.sandpit.internal:5000`. See
[Registry mirror](templates.md#registry-mirror). The mirror sends its
requests to the registries on the host, and the policy of the sandbox
applies to each of them:

- The gateway asks the policy for the host and the port of each request to
  a registry. This applies also to a token server and to a redirect host,
  for example the CDN of a registry. Each of these hosts needs its own
  allow rule. The `balanced` preset allows the hosts of the public
  container registries.
- When the policy refuses a host, the mirror answers 403 `DENIED`, and the
  pull fails. The deny record names the refused host and the image that
  the mirror needed it for.
- The private address block, the published port block, the upstream proxy
  and the connection limits apply as for other connections.
- The policy log has one record for each request of the guest to the
  mirror, with the path type `mirror`. A request that went to a registry
  has the rule of the registry host, or the first deny. A request that the
  mirror answered itself has the rule ID `builtin:mirror`. Examples are the
  version check (`/v2/`), data from the cache, and a request that the
  mirror does not serve. These records have the same limits as the records
  of denied connections. See [Many records](#many-records).
- The mirror is off for a sandbox when `mirror.enabled` was `false` at its
  start, or when the cache did not open. Then the gateway denies each
  connection to the mirror with the rule ID `builtin:gateway`.

## Connection limits

- A sandbox can have at most 1024 open connections and 1024 upstream
  connections at a time. The gateway closes extra connections and refuses
  extra upstream connections, with the rule ID `builtin:stream-limit`. It
  writes at most one record each minute for the closed connections, with
  their number.
- A connection that the gateway closed stays open in the network stack of
  the sandbox until the program closes it, or until the program sends
  nothing for 5 minutes. The gateway keeps at most 1024 such connections
  for a sandbox, over the open connections. At this limit, it takes no new
  connection until one ends.
- A program can close only its sending side of a connection and still
  receive, for as long as data comes. A response, or a connection with one
  side closed, ends when the program takes no data for 5 minutes. The
  record then says so.
- From an upstream HTTP/2 server, the gateway takes at most 1 MiB of each
  response and 2 MiB of each connection that the program has not read yet.
- The proxy accepts `CONNECT` only in HTTP/1.1. A `CONNECT` in HTTP/2 gets
  the status 501, with the rule ID `builtin:invalid-request`.

## Approvals

With approvals on, the gateway holds a connection that no rule matches and
asks you to decide. The question replaces the default deny of the preset.
Approvals are off by default. Keep them off for unattended runs.

1. Turn on approvals:

   ```console
   $ sandpit policy approvals on --timeout 2m
   ```

   A connection then waits 2 minutes for your answer. The default is
   30 seconds.

2. Show the requests, and answer them with keys:

   ```console
   $ sandpit approvals --follow
   ```

In a terminal, `sandpit approvals --follow` shows one request at a time. One
key answers it:

| Key | Answer | Scope |
| --- | --- | --- |
| `o` | Allows this connection only. | `once` |
| `s` | Also adds an allow rule for the sandbox. | `sandbox` |
| `A` | Also adds a global allow rule. | `always` |
| `d` | Denies this connection. | |
| `q` | Stops the command. The requests continue to wait. | |

You can also answer in a second terminal or in a script:

```console
$ sandpit approvals
$ sandpit approve ID --scope sandbox
$ sandpit deny ID ID
```

- `sandpit approve` and `sandpit deny` take one or more IDs. With `--all`,
  they answer each request that waits now. `sandpit approve --all` shows the
  requests and asks you first.
- With no `--scope`, the scope is `once`.
- `sandpit policy approvals` with no argument shows the state.
  `sandpit approvals` also tells you when approvals are off.
- `sandpit policy approvals off` turns approvals off.

The terminal dashboard ([`sandpit tui`](tui.md)) and the desktop app also
show the requests, and can turn approvals on. The settings are
`approvals.enabled` and `approvals.timeout`.

`sandpit deny` blocks this connection only, and adds no rule. A later
connection to the same host and port asks again. To block a host for
longer, add a deny rule, for example `sandpit policy deny network HOST`.
The API refuses a deny with the scope `sandbox` or `always`.

- With no answer before the timeout, the decision is deny, with the rule ID
  `approval:timeout`.
- The gateway joins the requests for the same sandbox, host and port into
  one approval.
- A sandbox can have at most 5 approvals that wait. The gateway denies new
  requests above this limit, with the rule ID `approval:limit`.
- An approval shows a warning only when something is unusual. Examples are a
  connection with no host name, and a host name with encoded letters
  (`xn--`), which can look like the name of another site.
- The rules that an approval adds have the source `approval` in the policy
  file.

### Approvals of SSH signatures

By default, a sandbox with SSH agent forwarding asks for an approval
before each signature, also when `approvals.enabled` is `false`. A sandbox
that you make with `--ssh-confirm=false` does not ask. `sandpit approvals`
shows these requests with the kind `ssh-sign`. Connections have the kind
`network`.

- For a signature, the scope `sandbox` allows the key until the sandbox
  stops, and adds no rule. The scope `always` is not valid.
- The `approvals.timeout` setting also applies to signatures. With no
  answer, the signature is denied.
- Signatures and connections count in the same limit of 5 approvals that
  wait for each sandbox.
- A signature approval adds no record to the policy log. The event stream
  sends an `ssh.signature` event.

See [Approve signatures](credentials.md#approve-signatures).

### Approvals of URLs

A program in the sandbox can open a URL with the browser shim of Sandpit,
for example for an OAuth login. The daemon then decides if it opens the
URL in a browser on the host. See
[Log in in the sandbox](credentials.md#log-in-in-the-sandbox).

1. The daemon refuses a URL that is not `https`, has a port other than
   443, has user information or a fragment, has a host that is not ASCII,
   or has more than 8192 bytes.
2. The network policy of the sandbox decides as for an HTTP `GET` request
   to the host and the path of the URL. A deny rule always wins.
3. A login URL of a service of the sandbox opens when a rule allows its
   host.
4. A URL to a host that you allowed for the sandbox before opens.
5. With approvals on, each other URL waits for your answer. With approvals
   off, the URL does not open.

`sandpit approvals` shows these requests with the kind `browser`. The
`TARGET` column shows the URL. A long URL is cut in the table, and the full
URL follows on its own line. Read the full URL before you allow it, because
the URL comes from the sandbox.

- `sandpit approve ID` opens this URL only. With `--scope sandbox`, later
  URLs to the same host from that sandbox open with no question until the
  sandbox stops. The scope `always` is not valid. A URL approval adds no
  rule.
- `sandpit deny ID` refuses this URL only. The next URL asks again.
- With no answer before the timeout, the URL does not open.
- A sandbox can send at most 5 URLs in each minute. The daemon handles at
  most 2 URLs of one sandbox at the same time.
- URLs and connections count in the same limit of 5 approvals that wait
  for each sandbox.
- The event stream sends an `oauth.browser` event with the decision for
  each URL. Above the rate limit, it sends one event in each minute.

## Decision hooks

A decision hook is an executable or an HTTP endpoint that decides about a
connection when no rule matches. The policy engine calls it before it asks
you and before the default of the preset. Use it for company rules, for
example in OPA or Cedar.

Add hooks to the settings file with `sandpit settings edit`, then restart
the daemon:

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
{"sandbox": "claude-my-app", "phase": "http", "host": "api.example.com", "ip": "203.0.113.7", "port": 443, "method": "GET", "path": "/v1/items"}
```

- `phase` is `connection`, `http` or `dns`.
- `method` and `path` are present only for a decision about one HTTP
  request (the `http` phase). `path` has no query string, because a query
  string can hold a secret.
- The `http` phase occurs for plain HTTP, and for HTTPS when the gateway
  decrypts TLS for the host. It decrypts TLS only for a host with an HTTP
  rule or a credential. For each other HTTPS host, the hook decides about
  the connection, and it does not see the method or the path.
- `sandbox` is empty when a check is not for one sandbox, for example
  `sandpit policy check` with no `--sandbox`.
- At the `dns` phase, the sandbox asks for the address of a name that no
  rule lets resolve. Then `port` is 0, and the input has no `ip`, `method`
  or `path`. The daemon asks the hooks at this phase only when approvals
  are off. When a hook allows the name, the hooks still decide each
  connection to that name.

The hook returns this JSON (on stdout for `exec`, as the response body for
`url`):

```json
{"decision": "allow", "reason": "approved vendor"}
```

`decision` is `allow`, `deny` or an empty string. An empty string means that
the hook does not decide. A failure, a timeout or bad output also means that
the hook does not decide. The default timeout is 2 seconds. The daemon log
then has the warning `decision hook failed`, at most one time a minute for
each hook. To see it, run `sandpit daemon logs`.

An `exec` hook runs with no shell. It gets a small environment: the
variable `SANDPIT_HOOK=decision` and some variables of the daemon, for
example `PATH`, `HOME` and `LANG`. It does not get the other variables of
the daemon. [Decision hooks](configuration.md#decision-hooks) in the page
about the configuration gives the list.

Before each run of an `exec` hook, the daemon checks the program and its
folder, as for a [lifecycle hook](configuration.md#lifecycle-hooks). On
Linux and macOS, they must belong to the daemon user or to root, and group
and others must not have write access. When a check fails, the hook does
not decide. Keep the program in a folder that only you can write, for
example `~/bin` with mode 0755.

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

## Organisation policy

On a managed computer, an administrator can install an organisation
policy. It is a signed bundle in a system folder. Each daemon on the
computer applies it before your rules, and you cannot change it.
[Organisation policy](org-policy.md) tells how an administrator makes
and deploys a bundle.

To see the organisation policy:

```console
$ sandpit policy org show
```

- `sandpit policy ls` starts with a line that gives the name, the serial
  and the mode of the organisation policy. Its rules have the source
  `org (locked)`.
- You cannot remove or change a locked rule. A change that the
  organisation policy does not allow fails with exit code 125 and the
  hint "Ask your administrator. Run: sandpit policy org show".
- In the `closed` mode, a sandbox can reach only the hosts that the
  organisation policy allows. Your rules can narrow this, but they cannot
  widen it.
- In the `open` mode, your rules and the preset apply as usual, after
  the rules of the organisation.
- The organisation policy can set your preset, or limit it with a widest
  preset. `sandpit policy reset` uses that preset.
- The organisation policy can turn approvals off. The gateway then denies
  each request that would ask you.
- The decision hooks of the organisation run before your rules. The rule
  ID of their decisions starts with `org:hook:`.

`sandpit policy check` tells when the organisation policy makes the
decision. These rule IDs come from the organisation policy:

| Rule ID | Decision |
| --- | --- |
| `org-ID`, or `o-` and 8 hex digits | A locked rule of the organisation. |
| `org:not-allowed` | The closed mode denies a host that no organisation rule allows. |
| `org:http-not-allowed` | The HTTP rules of the organisation do not allow this method or path. |
| `org:hook:NAME` | A decision hook of the organisation. |
| `org:invalid` | The bundle is not valid or expired, so the gateway denies all traffic. |

When the bundle is not valid or expired, Sandpit fails closed. It denies
all network traffic and refuses new sandboxes. Running sandboxes keep
running with no network. Ask your administrator for a valid bundle.

## Kit rules

A sandbox from kits can get network rules from its kits:
`network-policy@1` or `network-policy@2` (see [Kits](kits.md)). The kits
give rules for two phases. The **install** phase lasts while the install
hooks run. The **runtime** phase starts after the install. Only the rules
of the current phase apply.

A kit rule has the source `kit` and the field `kit_phase`. Its ID is `k-`
and 8 hex digits of the SHA-256 of the rule text. `sandpit policy ls` and
`sandpit policy check` show the kit rules of the current phase only.
`sandpit policy rm` refuses a kit rule. To change kit rules, recreate the
sandbox with other kits.

The daemon changes the kit host pattern `*` to `**`. A kit cannot allow an
IP address, an address range or a name of the sandbox network.

For a sandbox with kit rules, the policy engine uses this sequence:

1. The [organisation policy](#organisation-policy). Kit rules cannot
   widen it.
2. Your deny rules, and the deny rules of environment files, approvals
   and templates.
3. The kit deny rules of the current phase.
4. The built-in blocks: the sandbox network, host services and private
   addresses. A kit rule cannot open them.
5. The kit allow rules of the current phase.
6. Your allow rules and the other local allow rules, then the
   [decision hooks](#decision-hooks).
7. The default deny of the kits, with the rule `kit:default-deny`.

Thus:

- A kit deny rule wins over your allow rule.
- Your deny rule wins over a kit allow rule.
- Your allow rule wins over `kit:default-deny`.
- The preset (`balanced` or `allow-all`) does not apply.
- A name that no rule can match gets NXDOMAIN with `kit:default-deny`.

With approvals on, a connection that no rule allows asks you only in the
runtime phase. In the install phase, the connection gets
`kit:default-deny` with no question, so that the install never waits for
a person.

### HTTP rules of kits

A `network-policy@2` entry with methods or paths gives a network allow
rule and an HTTP allow rule for its hosts. Such a host is **bounded**:

- The gateway allows only the HTTP requests that the HTTP rules of the
  kits allow. Other requests get `builtin:http-not-allowed`.
- Traffic that is not HTTP gets `kit:http-only`. TLS that the gateway
  cannot decrypt, for example from a client that pins its certificates,
  also gets `kit:http-only`.
- An unbounded kit allow entry for the same host opens that host or port
  for all traffic. For example, with `api.example.com` bounded and
  `api.example.com:22` unbounded, port 22 is open for all traffic.
- Your allow rule for a bounded host also opens it for all traffic.

### Kit rules after a restart or a recreate

- The daemon keeps kit rules in memory. After a daemon restart, a stopped
  kit sandbox shows no kit rules until its next start.
- A recreate of a running kit sandbox keeps the old kit rules until the
  recreate stops the sandbox. The new rules apply from the next start:
  first the install phase, then the runtime phase.

### Host ports of kits

A host port of `host-port@1` needs no network rule. Each connection or UDP
flow gives one policy log record with the path type `host-port` and the
rule `kit:host-port`. A connection gets `kit:host-port-removed` when the
active kits do not have the host port any more. It gets
`builtin:published-port` when the host address is a published port of a
sandbox.

The organisation policy applies to each new connection of a host port. A
connection gets `org:invalid` when the organisation policy is not valid
or expired. It gets `kit:host-port-removed` when the organisation policy
denies `host-port@1`.

## A blocked connection in the sandbox

The gateway tells a program in the sandbox that the policy blocked its
connection:

| Connection | Answer |
| --- | --- |
| HTTPS through the proxy settings (`CONNECT`) | The status line `403 Blocked by Sandpit policy (RULE-ID)`, and the page below. |
| Plain HTTP, and HTTPS that the gateway decrypts | The status 403 and the page below. |
| HTTPS with no proxy settings | The TLS alert `access_denied`. |
| A name that no rule can allow | The DNS answer `NXDOMAIN`. |
| Other TCP | The gateway closes the connection. |

Each 403 has the header `X-Sandpit-Blocked` with the rule ID.

Many programs show only the status line of a failed `CONNECT`:

- Go: `Get "https://api.stripe.com/": Blocked by Sandpit policy (preset:default-deny)`
- Python: `Tunnel connection failed: 403 Blocked by Sandpit policy (preset:default-deny)`
- curl and Git: `CONNECT tunnel failed, response 403`. To see the status
  line and the page, run `curl -v`.
- Node.js: `Proxy response (403) !== 200 when HTTP Tunneling`

The page tells the host, the rule and the reason. If a rule can allow the
request, the page has the complete command:

```text
Blocked by Sandpit policy

Host:   api.stripe.com:443
Rule:   preset:default-deny
Reason: No rule allows api.stripe.com:443, and the balanced preset denies all other destinations.

To allow this host, run on the host:

  sandpit policy allow network api.stripe.com:443 --sandbox claude-my-app
```

Read a command from a sandbox before you run it. The agent chooses the
host, the method and the path in it. To allow the host in all sandboxes,
remove `--sandbox NAME` from the command.

When the host is in a [group](#groups-of-hosts), the page also has the
command that allows the group.

After `sandpit run` and `sandpit attach` end, the CLI shows the hosts that
the policy blocked during the session, with the commands that allow them:

```text
Sandpit blocked 2 hosts in this session:
  api.stripe.com:443 (12 times). To allow it, run: sandpit policy allow network api.stripe.com:443 --sandbox claude-my-app
  huggingface.co:443 (1 time). To allow it, run: sandpit policy allow network huggingface.co:443 --sandbox claude-my-app
    Or allow all hosts of the group huggingface: sandpit policy allow group huggingface --sandbox claude-my-app
```

With `--quiet`, the CLI does not show this list.

Sandpit also tells the agent how a block looks and which command allows a
host. See [The text for the agent](concepts.md#the-text-for-the-agent).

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

4. Count the denied connections of the last day for each host, and show the
   commands that allow the hosts:

   ```console
   $ sandpit policy log --summary --decision deny --since 1d
   ```

The command has these options:

| Option | Effect |
| --- | --- |
| `--sandbox NAME` | Only the records of this sandbox. The command shows a warning when no sandbox has the name. |
| `--decision allow` or `deny` | Only the records with this decision. |
| `--dest PATTERN` | Only the records of a [host pattern](#host-patterns), an IP address or a range, for example `'*.example.com'`. The value `'*'` gives the [summary records](#many-records) for more than one host. |
| `--rule ID` | Only the records of a rule, for example `preset:default-deny`. |
| `--since TIME` | Only the records after a time (`2026-11-28T10:00:00Z`) or in the last period (`10m`, `2d`). |
| `--limit N` | The newest N records. The default is 100. With `--limit 0 --follow`, the command shows only new records. |
| `--wide` | Also the IP address, the bytes and the duration. |
| `--summary` | One line for each destination and rule, with the number of records. The number includes the records that a [summary record](#many-records) stands for. |
| `--follow` | Waits for new records. |

Each record has these fields:

| Field | Value |
| --- | --- |
| `time` | The time of the decision. |
| `sandbox` | The sandbox name. |
| `host`, `ip`, `port` | The destination. The host `*` is for a [summary record](#many-records) of more than one host. |
| `path_type` | `forward` (proxy settings), `intercepted` (TLS decrypted), `transparent` (no proxy settings), `tcp` (raw TCP), `dns`, `mirror` (a request to the [registry mirror](#registry-mirror)), `udp` (blocked UDP packets), or `icmp` (blocked `ping` packets). |
| `decision` | `allow` or `deny`. |
| `rule_id` | The rule that made the decision, or a built-in ID. |
| `reason` | The reason in plain words. |
| `kind` | `network`, or `credential-misuse` for a blocked secret. |
| `bytes_sent`, `bytes_received`, `duration_ms` | The size and the duration of the connection. |
| `method`, `path`, `status` | The HTTP request, for intercepted requests and mirror requests only. |
| `count`, `since` | Only in a [summary record](#many-records): the number of the records that it stands for, and the time of the first one. |

Built-in rule IDs:

| Rule ID | Meaning |
| --- | --- |
| `builtin:private-address` | The address is in a blocked range. No rule can allow `localhost`, `0.0.0.0` and `::`. |
| `builtin:gateway` | The destination is an address of the sandbox network. No rule can allow it. |
| `builtin:host-services` | A host service connection with no rule. |
| `builtin:published-port` | The destination is the host address of a published port of a sandbox. No rule can allow it. |
| `builtin:http-not-allowed` | No `allow: http` rule matches the request. |
| `builtin:credential-misuse` | The request sent a credential or its placeholder to a host outside its binding. |
| `builtin:credential-host` | The request sent only the placeholder of a service to another host of the same provider. The gateway gives that credential to other hosts only. No network rule changes this decision. See [Another host of the same provider](credentials.md#another-host-of-the-same-provider). |
| `builtin:interception-required` | The host needs TLS decryption or HTTP checks that the gateway cannot do on this connection. |
| `builtin:dns-approvals` | A DNS answer with a placeholder address, because approvals are on. |
| `builtin:dns-limit` | The sandbox sent too many SRV, TXT, MX and CNAME queries. See [Other DNS records](#other-dns-records). |
| `builtin:udp-blocked` | The gateway blocks UDP other than DNS. No rule can allow it. |
| `builtin:icmp-blocked` | The gateway blocks ICMP, for example `ping`. No rule can allow it. |
| `builtin:stream-limit` | The sandbox reached its limit of open connections or upstream connections. |
| `builtin:invalid-request` | The request has no valid destination, or the gateway cannot handle it, for example a `CONNECT` in HTTP/2. |
| `builtin:mirror` | The registry mirror answered the request itself, with no request to a registry. Examples are the version check and data from the cache. |
| `builtin:oauth-blocked` | The request went to an OAuth endpoint that the gateway blocks, for example an endpoint that makes an API key. See [Credentials](credentials.md). |
| `builtin:daemon-api` | The destination is the TLS listener of the Sandpit daemon. No rule can allow it. See [Remote access](remote.md). |
| `builtin:credential-rate-limit` | A credential binding of the sandbox is over its rate limit (`credentials.rate_limits`). The gateway did not send the request. It answers with HTTP 429 and a `Retry-After` header. An MCP call gets the MCP error `-32003`. See [Credentials](credentials.md). |
| `builtin:credential-place` | The request has the placeholder of a custom secret only in a place where the gateway does not write the value, for example in the body. See [Places of a custom secret](credentials.md#places-of-a-custom-secret). |
| `builtin:only-injected` | The setting `credentials.only_injected` is on, and the request does not have the credential of the gateway. See [Keys that are not yours](#keys-that-are-not-yours). |
| `builtin:usage-budget` | The sandbox used its budget, and the budget has the action `block`. The gateway did not send the request to the model API. It answers with HTTP 400 and the error object of the API. See [Budgets](usage.md#budgets). |
| `preset:allow-all` | The `allow-all` preset allowed the connection. |
| `preset:default-deny` | No rule matched, and the preset denied the connection. |
| `approval:once` | You allowed this connection one time. |
| `approval:denied` | You denied the connection. |
| `approval:timeout` | You did not answer the approval before its timeout. |
| `approval:limit` | The gateway did not ask you, because 5 approvals already wait for the sandbox. |
| `hook:<name>` | A decision hook made the decision. |

The daemon writes each record to the disk at once. Only the
[summary records](#many-records) come later. When the daemon cannot write a
record, for example because the disk is full, the record is lost. The
decision does not change: the daemon does not stop the traffic. The event
stream still has the record. `sandpit doctor` and `sandpit system info`
show the number of lost records, and the daemon log has the time.

The log file is `~/.local/state/sandpit/audit.jsonl`, one JSON record on
each line. At 64 MiB, the daemon moves it to `audit.jsonl.1` and starts a
new file. The log never contains header values, request bodies or secrets.

The API gives the same records at `GET /v1/policy/log`, and the event
stream sends a `network.decision` event for each record. See
[API](api.md#events). For a SIEM, Sandpit also gives the records in the
OCSF format. See [OCSF export](#ocsf-export).

### Many records

All sandboxes write to the same log file. So that a sandbox in a loop does
not push the records of the other sandboxes out, Sandpit limits these
records of each sandbox:

- Denied connections and requests.
- Allowed connections and requests that fail before the gateway is connected
  to a server, for example because the name does not exist.
- DNS queries.
- Requests to the registry mirror that need no connection to a registry.
- Refused MCP calls, and calls to an MCP server that is not available.
- Connections of the MCP gateway and of `host-port@1` that fail.

There are two limits:

- **Equal records.** The log gets the first 10 records of each minute with
  the same destination, rule, method and path. When the method or the path is
  different, it gets at most 20 denied records with the same destination and
  rule. Summary records at the end of the minute stand for the others.
- **All records of a sandbox.** The log gets 500 records at once, and then
  one record each second. A record of more than 512 bytes counts as more
  than one record. For the records over this limit, the log gets one summary
  record each minute for each rule. When they are for more than one
  host, the summary record has the host `*`.

Sandpit keeps 100 of the 500 records for new destinations. So a program that
tries the same hosts again and again does not hide a new blocked host.

A summary record has the fields `count` and `since`, and its reason tells
the number of records:

```text
590 more records like this in the last 1m0s. No rule matched, and …
```

A summary record has a method, a path, a status and an IP address only when
they are the same in all the records that it stands for.

`sandpit policy log` shows the open summaries at once, and does not wait for
the end of the minute. The filter `--dest` does not find a host in a summary
record with the host `*`. When the log has such records, the command tells
you their number. To see them, use `--dest '*'`.

The records of connections to a server have no such limits. Sandpit always
writes each of them.

### Open connections

The policy log has an allowed connection only after its end, because the
record has the bytes and the duration. To see the connections that are open
now, use this command:

```console
$ sandpit policy connections --sandbox NAME
```

The table has the host, the rule that allowed the connection, the time since
the start, and the bytes until now. For a TLS connection that the gateway
decrypts, the table has the connection and also each request that runs. It
does not have the connections of published ports and of `host-port@1`. For
each sandbox, the list has at most 1000 connections, the oldest ones.

The API gives the same list at `GET /v1/policy/connections`.

## OCSF export

Sandpit can give the policy log and the events of the daemon as
[OCSF](https://schema.ocsf.io/1.10.0/) 1.10.0 records, so that a SIEM can
read them. Each record is one JSON object on one line (JSON lines). The
records use the `host` profile. A record with an action, for example a
network decision or a resolved approval, also uses the `security_control`
profile.

To get the records, use one of these commands or API calls:

| Command | API call | Records |
| --- | --- | --- |
| `sandpit policy log --format ocsf` | `GET /v1/policy/log/ocsf` | The policy log, oldest first. |
| `sandpit policy log --format ocsf --follow` | `GET /v1/events?format=ocsf&types=network.decision` | The policy log, then each new decision. |
| `sandpit system events --format ocsf` | `GET /v1/events?format=ocsf` | Each new event of the daemon. |

The API calls answer with `Content-Type: application/x-ndjson`. They need
the `read` scope. `GET /v1/policy/log/ocsf` takes the parameters of
`GET /v1/policy/log` and `until`. Its default limit is 1000 records, and
its largest limit is 100000 records. The CLI shows 100 records unless you
set `--limit`.

`GET /v1/events?format=ocsf` takes the `types` and `sandbox` parameters
and the `Last-Event-ID` header of the event stream. The
`metadata.sequence` field of each record is the sequence number of the
event. Send it as `Last-Event-ID` to continue after this record. An empty
line keeps the connection open. Skip empty lines.

To copy the policy log to a file for a SIEM:

```console
$ sandpit policy log --format ocsf --limit 100000 > decisions.ocsf.jsonl
```

To send each new event to a file:

```console
$ sandpit system events --format ocsf >> sandpit.ocsf.jsonl
```

### Classes

| Sandpit record or event | OCSF class | Activity |
| --- | --- | --- |
| Network decision: TCP, forward proxy, transparent proxy, mirror, host port | Network Activity (4001) | Traffic (6) for allow, Refuse (5) for deny |
| Network decision with an HTTP method | HTTP Activity (4002) | The HTTP method, for example Get (3) or Post (6). Other (99) for a method that OCSF does not list |
| MCP call | HTTP Activity (4002) | Post (6) |
| DNS query | DNS Activity (4003) | Query (1) |
| Credential misuse | Detection Finding (2004) | Create (1) |
| `alert` | Detection Finding (2004) | Create (1) |
| `approval.requested`, `approval.resolved` | Entity Management (3004) | Create (1), Update (3) |
| `org.policy` | Entity Management (3004) | Update (3) |
| `token` | Authentication (3002) | Logon (1) for a refused token. Other (99) for a new or a revoked token |
| `sandbox.state` | Application Lifecycle (6002) | Install (1) for `creating`, Remove (2) for `removed`, Start (3) for `running`, Stop (4) for `stopped`, or Other (99) for the other states |
| All other event types | Base Event (0) | Other (99), with the event type as `activity_name` |

### Fields

All records have these fields:

- `metadata.product.name` and `metadata.product.vendor_name` are
  `Sandpit`. `metadata.product.version` is the version of the daemon.
- `metadata.log_name` is `policy-log` for a record of the policy log, and
  `events` for a record of the event stream.
- For an event, `metadata.event_code` is the event type, and
  `metadata.uid` and `metadata.sequence` hold the sequence number.
- `metadata.original_time` is the time of the record, with nanoseconds.
  `time` has milliseconds since 1970. For a time before 1970, `time` is
  0.
- `device.hostname` is the host name of the computer of the daemon.
- `unmapped.sandpit` holds the Sandpit fields that have no OCSF attribute.

The name of the sandbox is in `src_endpoint.name` (network records and
approvals), in `evidences[].src_endpoint.name` (findings), or in
`application.name` (`sandbox.state`). A `sandbox.state` record with an
error, for example a sandbox that stopped because of an error, has the
status Failure.

The network records have these fields:

- `action` and `disposition` give the decision: Allowed or Denied, and
  Allowed or Blocked. `status_detail` is the reason.
- A deny has the severity Low. An allow has the severity Informational.
- `firewall_rule.uid` is the rule ID, for example `preset:default-deny`.
- `policy.name` is `local` for your rules. For a rule of the organisation
  policy, it is the name of the bundle, and `policy.version` is its serial
  number.
- `dst_endpoint` is the host name or the IP address, and the port.
- `traffic.bytes_out` and `traffic.bytes_in` are `bytes_sent` and
  `bytes_received`. `unmapped.sandpit.duration_ms` is the duration of the
  connection, because OCSF uses a duration only for aggregate records.
- A [summary record](#many-records) has `count`, `start_time` and
  `end_time`. No other record has them.
- `http_request.url` has the scheme, the host, the port and the path. It
  never has the query or the fragment.
- A DNS deny has `rcode` `NXDomain`, because the gateway answers a denied
  name with NXDOMAIN. A query over the limit (`builtin:dns-limit`) has
  `Refused`. A DNS allow has `rcode` `NoError` and the address in
  `answers`.
- An MCP call has `unmapped.sandpit.mcp_server`, `mcp_tool`, `mcp_method`,
  and `mcp_status` for a JSON-RPC error.

### What the records never contain

The records contain no secrets, tokens, header values, request bodies,
response bodies or diffs. The mapping copies only known fields:

- A Base Event record has only the data fields that Sandpit knows to be
  safe. For example, an `oauth.browser` record has the host and the path,
  but not the URL.
- An approval record names the host and the port, the key fingerprint or
  the kit. It never has the URL of a browser approval.
- Text from a sandbox, for example a host name or a reason, has no control
  characters, and has a length limit.

A client with a `read` token gets the same records as an administrator,
but an `oauth.browser` record has only the sandbox, the decision, the host
and the login flag.

### Schema changes

The tests of `internal/ocsf` check each record against a copy of the OCSF
1.10.0 schema in `internal/ocsf/testdata/ocsf-1.10.0`. The
`ocsf-drift.yml` workflow compares this copy with
[schema.ocsf.io](https://schema.ocsf.io/) each week. It runs only when the
repository variable `SANDPIT_OCSF_DRIFT` is `true`. To update the copy,
run:

```console
$ go test ./internal/ocsf -run TestOCSFSchemaDrift -update-schema
```

## Check a decision

`sandpit policy check` gives the decision for a destination without a
connection, and the rule that makes it:

```console
$ sandpit policy check https://api.github.com/user --sandbox claude-my-app
```

The result also tells you if the gateway decrypts TLS for the host. To
check an HTTP rule, give the method, for example `--method POST`. For a
denied destination, the command that allows it follows on standard error.
The command shows a warning when no sandbox has the name of `--sandbox`.

The check uses the rules only. It does not know the published ports. So
it can show `allow` for the host address of a published port, but the
gateway refuses the connection. See
[Published ports of other sandboxes](#published-ports-of-other-sandboxes).

## Common tasks

| Task | Command or rule |
| --- | --- |
| Let a sandbox use only one repository on GitHub | `sandpit policy allow github-repo OWNER/NAME --sandbox NAME` |
| Allow what a tool needs | `sandpit policy groups`, then `sandpit policy allow group NAME --sandbox NAME` |
| Find out what the policy blocked | `sandpit policy log --summary --decision deny --since 1d` |
| Git over SSH to GitHub | `sandpit policy allow network github.com:22`, and `--ssh-agent --ssh-key KEY` when you make the sandbox (see [SSH agent forwarding](credentials.md#ssh-agent-forwarding)) |
| A private registry on your network | `sandpit policy allow network 10.0.0.5:5000` |
| Block a telemetry host | `sandpit policy deny network telemetry.example.com` |
| A database on the host | `sandpit policy allow network host.sandpit.internal:5432 --sandbox NAME` |
| Only the model API, nothing else | `default: deny-all` in the policy file |
| A model server on the host | No rule. Use `sandpit run AGENT --provider NAME --model MODEL`, which adds the rules for this server (see [Local models](local-models.md#network-access)) |
