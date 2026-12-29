# Credentials

This page explains how Sandpit keeps your API keys, tokens and SSH keys out
of the sandbox: the built-in services, the OAuth logins, the custom secrets,
the placeholders, the injection on the host, the blocks for misuse, the
rate limits, the secret store, the credential helpers, and SSH agent
forwarding.

## How credential injection works

Your real secrets stay on the host. The sandbox sees only placeholders. An
agent with root in the sandbox can use a secret only through the gateway,
and only with the hosts of its service. It can never read the real value.

1. You put a secret in the store, for example with
   `sandpit secret set anthropic`. For a host that has no built-in
   service, you make a custom secret with `sandpit secret set-custom`.
2. The sandbox gets a placeholder in the variables of the service, for
   example `ANTHROPIC_API_KEY=sk-ant-sandpit-<32 random characters>`.
   Each sandbox gets different placeholders. A placeholder stays the same
   when the sandbox restarts.
3. For a request to a host of the service, the gateway decrypts TLS. It
   removes the auth headers that the service owns, and it writes the real
   value.
4. The gateway removes the real values from the responses, in case a server
   sends a value back.
5. If a placeholder or a real value goes to a host outside its service, the
   gateway blocks the request.

The gateway reads the secrets at request time. A new value of a secret has
an effect at once, with no restart. For a new secret, see
[New credentials and running sandboxes](#new-credentials-and-running-sandboxes).

The gateway never writes a real value into a plain HTTP request. Only
requests over TLS get real values.

### New credentials and running sandboxes

You can add a credential while a sandbox runs. A running sandbox gets the
placeholder of a new secret at once, with no restart. The new sessions of
the sandbox have it, for example the next `sandpit exec`.

A program that runs keeps the variables of its start, and an agent reads
its credential at its start. So `sandpit secret set`, `set-custom` and
`login` name each running sandbox where a step is necessary:

- The agent of a sandbox runs since before the change. Exit the agent, then
  start it again with `sandpit run AGENT --name NAME --continue`. The agent
  goes on with its conversation. The sandbox and the other programs in it
  run on.
- A sandbox gets the credential at its next start. This is a sandbox that
  started with an earlier version of Sandpit, or a sandbox that did not
  answer. Run `sandpit stop NAME`, then
  `sandpit run AGENT --name NAME --continue`.

For an agent with no conversations, for example `shell`, the commands are
`sandpit attach NAME` and `sandpit start NAME`.

When you remove a secret, the new sessions of the running sandboxes do not
have its variables.

A sandbox that is stopped gets the placeholder at its next start.

### A new sandbox with no credential

An agent with no credential shows its own login page in the sandbox, or it
stops. So `sandpit run` and `sandpit create` look for the credential of the
agent before they make a sandbox. In a terminal, they ask you what to do
when the host has none:

```console
$ sandpit run claude
The agent claude needs a credential, and the host has no secret for the service anthropic:
  1) Log in on the host (sandpit secret login anthropic)
  2) Set an API key (sandpit secret set anthropic)
  3) Continue with no credential
Choice [1]:
```

- When the variable of the service is set in your shell, for example
  `ANTHROPIC_API_KEY`, you can also select its value.
- OpenCode and Docker Agent work with many model providers. For these
  agents, type the name of a service to set its key.
- The credential goes into the global scope, for all sandboxes.
- With no terminal, and with `--no-input`, `--quiet` or `--format json`, the
  command shows a warning with the commands, and makes the sandbox.
- The command asks nothing when you give the agent a credential or another
  provider with `--env`, for example `--env CLAUDE_CODE_USE_BEDROCK=1`. It
  also asks nothing for a sandbox with kits.
- For an agent of an [agent file](agents.md#your-own-agents), the command
  does not ask. When the host has no secret for the `services` of the file,
  it shows a warning with the command, and makes the sandbox. There is no
  warning when the `env` of the file selects another provider.

## Built-in services

| Service | Guest variables | Hosts | Injection |
| --- | --- | --- | --- |
| `anthropic` | `ANTHROPIC_API_KEY` | `api.anthropic.com` | `x-api-key` for an API key, or `Authorization: Bearer` for an OAuth token (a value that starts with `sk-ant-oat`) |
| `openai` | `OPENAI_API_KEY` | `api.openai.com` | `Authorization: Bearer` |
| `google` | `GEMINI_API_KEY`, `GOOGLE_API_KEY` (the `gemini` agent gets only `GEMINI_API_KEY`) | `generativelanguage.googleapis.com` | `x-goog-api-key`, and the placeholder in the `key` query parameter. The gateway removes another `key` and the `Authorization` header. |
| `github` | `GH_TOKEN`, `GITHUB_TOKEN` | `api.github.com`, `github.com` | `Authorization: Bearer` for the API, and Basic auth with the token as the password for Git over HTTPS |
| `copilot` | `COPILOT_GITHUB_TOKEN` | `api.github.com`, `**.githubcopilot.com` (all subdomains), `copilot-proxy.githubusercontent.com` | `Authorization: Bearer`. See [GitHub Copilot CLI](#github-copilot-cli). |
| `mistral` | `MISTRAL_API_KEY` | `api.mistral.ai` | `Authorization: Bearer` |
| `groq` | `GROQ_API_KEY` | `api.groq.com` | `Authorization: Bearer` |
| `xai` | `XAI_API_KEY` | `api.x.ai` | `Authorization: Bearer` |
| `openrouter` | `OPENROUTER_API_KEY` | `openrouter.ai` | `Authorization: Bearer` |
| `aws` | `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY` | `bedrock-runtime.<region>.amazonaws.com`, `bedrock-runtime-fips.<region>.amazonaws.com` | The gateway signs the request again with AWS Signature Version 4 (SigV4). See [Amazon Bedrock](#amazon-bedrock). |
| `kiro` | `KIRO_API_KEY` | `q.us-east-1.amazonaws.com`, `q.eu-central-1.amazonaws.com`, `runtime.us-east-1.kiro.dev`, `runtime.eu-central-1.kiro.dev`, `management.us-east-1.kiro.dev`, `management.eu-central-1.kiro.dev` | `Authorization: Bearer`. See [Kiro CLI](#kiro-cli). |
| `cursor` | `CURSOR_API_KEY` | `api2.cursor.sh` | `Authorization: Bearer` for the exchange of the key, and sealed session tokens for the other requests. See [Cursor CLI](#cursor-cli). |
| `factory` | `FACTORY_API_KEY` | `api.factory.ai` | `Authorization: Bearer` |

You can use all the services in this table now. `sandpit services` lists
the services, and the `SET` column shows the services that have a secret.
The API lists the services at `GET /v1/services`.

The services `anthropic`, `openai` and `google` also take an OAuth login in
place of an API key. See [OAuth logins](#oauth-logins).

An agent gets the placeholders of the services of its adapter or template.
A sandbox gets a placeholder only for a service that has a secret in the
store.

| Agent | Services |
| --- | --- |
| `claude` | `anthropic`, `aws`, `github` |
| `codex` | `openai`, `github` |
| `gemini` | `google`, `github` |
| `copilot` | `github`, `copilot` |
| `opencode` | `anthropic`, `openai`, `google`, `aws`, `openrouter`, `groq`, `mistral`, `xai`, `github` |
| `kiro` | `kiro`, `github` |
| `docker-agent` | `anthropic`, `openai`, `google`, `aws`, `openrouter`, `groq`, `mistral`, `xai`, `github` |
| `antigravity` | `google`, `github` |
| `cursor` | `cursor`, `github` |
| `droid` | `factory`, `github` |
| `goose` | `anthropic`, `openai`, `google`, `aws`, `openrouter`, `groq`, `mistral`, `xai`, `github` |
| `grok` | `xai`, `github` |
| `pi` | `anthropic`, `openai`, `google`, `aws`, `openrouter`, `groq`, `mistral`, `xai`, `github` |
| `shell` | `github` |

A sandbox from an earlier version of Sandpit gets the new services of its
agent at its next start, for example `aws`. The placeholders that the
sandbox has already do not change. The services come from the agent and
from the `io.sandpit.agent.services` label of the template of the sandbox,
as for a new sandbox. A sandbox always uses the template that it was made
with. A sandbox of an old `claude-code` template does not get `aws` when
the label of that template does not list `aws`. To use `aws` in such a
sandbox, remove the sandbox and make it again.

### Amazon Bedrock

The `aws` service gives an agent access to the Amazon Bedrock runtime API.
The sandbox never gets the real AWS key. The gateway signs each request to
a Bedrock runtime host again with the real key.

The value of the `aws` secret is an AWS access key: the access key ID, the
secret access key and, for temporary credentials, the session token.

To set the key in a terminal:

1. Run the command:

   ```console
   $ sandpit secret set aws
   ```

2. Type or paste the access key ID, the secret access key and the session
   token when the command asks for them. Press Enter at the session token
   prompt if your key has no session token. The command does not show the
   values.

To set the key from the AWS CLI:

```console
$ aws configure export-credentials --format process | sandpit secret set aws --value-stdin
```

On stdin, the command reads the key as JSON in the `credential_process`
format of the AWS CLI. The daemon refuses a value that is not a complete
key. Temporary credentials expire. When the key has an `Expiration` time
in the past, the gateway does not sign the request. Set a new value.

To copy the key from the variables of your shell:

```console
$ sandpit secret import-env AWS_ACCESS_KEY_ID
```

The command reads `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY` and
`AWS_SESSION_TOKEN` (optional) together.

The sandbox gets two placeholders:

- `AWS_ACCESS_KEY_ID=AKIASANDPIT<32 random characters>`
- `AWS_SECRET_ACCESS_KEY=sandpit-aws-<32 random characters>`

The sandbox gets no `AWS_SESSION_TOKEN`. The gateway writes the session
token into each request itself. The AWS SDK in the sandbox signs the
request with the placeholders. The gateway removes that signature and the
`X-Amz-Date`, `X-Amz-Security-Token` and `X-Amz-Content-Sha256` headers,
and signs the request again. The new signature covers the `Content-Type`,
`Host`, `X-Amz-Date` and `X-Amz-Security-Token` headers and the body.

The gateway removes each part of the real key from the responses. It
writes the placeholder in place of the access key ID and of the secret
access key, and `[redacted]` in place of the session token.

To use Claude Code with Bedrock, give the region and the Bedrock setting
of Claude Code to the agent:

```console
$ sandpit run claude . --env CLAUDE_CODE_USE_BEDROCK=1 --env AWS_REGION=us-east-1
```

The region comes only from the host name of the request, for example
`us-east-1` in `bedrock-runtime.us-east-1.amazonaws.com`. The `balanced`
preset allows the Bedrock runtime API in the most used regions. For other
regions and for the FIPS hosts, add a rule. See
[The balanced preset](network-policy.md#the-balanced-preset).

These limits apply:

- The gateway reads the whole request body before it signs the request.
  The largest body is 32 MiB. All requests of one sandbox can hold at most
  128 MiB of bodies at the same time. A larger body gets HTTP status 413.
  A sandbox that is at its limit gets 413 until other requests are
  complete.
- Bedrock bidirectional streaming is not supported. A request body of the
  type `application/vnd.amazon.eventstream` gets HTTP status 501. Streaming
  responses, for example `InvokeModelWithResponseStream`, work.
- The gateway signs only for the Bedrock runtime hosts. The control plane
  (`bedrock.<region>.amazonaws.com`) and other AWS services do not get a
  signature. A request to these hosts with a placeholder is misuse, and the
  gateway blocks it.
- Bedrock API keys (`AWS_BEARER_TOKEN_BEDROCK`) are not supported.

### GitHub Copilot CLI

The `copilot` service gives Copilot CLI its own GitHub token. Copilot CLI
reads `COPILOT_GITHUB_TOKEN` before `GH_TOKEN` and `GITHUB_TOKEN`.

The value of the `copilot` secret must be one of these tokens:

- A fine-grained personal access token with the "Copilot Requests"
  permission.
- An OAuth token (it starts with `gho_`), for example the token that
  `gh auth token` shows.

Copilot CLI refuses a classic personal access token (it starts with
`ghp_`).

To set the token:

```console
$ sandpit secret set copilot
```

The sandbox gets the placeholder
`COPILOT_GITHUB_TOKEN=github_pat_sandpit<32 random characters>`. The
placeholder of the `github` service still starts with `ghp_sandpit`.

- The `copilot` service never uses the `github` secret. When a sandbox has
  the `copilot` service, no `copilot` secret and a `github` secret,
  `sandpit run` and `sandpit create` show a warning. Copilot CLI then reads
  `GH_TOKEN` and refuses its placeholder. Set the `copilot` secret.
- The gateway writes the token into each request to `api.github.com`, so
  the agent can call each endpoint that the token allows. Give the token
  only the "Copilot Requests" permission.
- The `copilot` and `github` services both bind `api.github.com`. See
  [Two services for one host](#two-services-for-one-host).

### Kiro CLI

The `kiro` service gives Kiro CLI a Kiro API key. A Kiro API key starts
with `ksk_`, and it needs a Kiro Pro, Pro+, Pro Max or Power plan. The Kiro
documentation says that API keys are for non-interactive use, such as
headless and CI/CD workflows.

To set the key:

```console
$ sandpit secret set kiro
```

The sandbox gets the placeholder
`KIRO_API_KEY=ksk_sandpit<32 random characters>`. Kiro CLI sends the key in
`Authorization: Bearer`, with the header `TokenType: API_KEY`. The gateway
writes the real key and does not change `TokenType`.

A Kiro sign-in in the sandbox wins over the API key, and it keeps the real
tokens in the sandbox. Do not sign in to Kiro in the sandbox. The sign-in
hosts are not bound to the `kiro` service.

### Cursor CLI

The `cursor` service gives Cursor CLI a user API key. A Cursor API key
starts with `crsr_`. Make it in the Cursor dashboard, under
**Integrations**.

To set the key:

```console
$ sandpit secret set cursor
```

The sandbox gets the placeholder
`CURSOR_API_KEY=crsr_sandpit<32 random characters>`. At each start, Cursor
CLI exchanges the key for session tokens, and it sends a session token with
each other request:

1. Cursor CLI sends the placeholder to
   `https://api2.cursor.sh/auth/exchange_user_api_key`. The gateway writes
   the real key into this request only.
2. The gateway encrypts the two tokens of the answer, and gives the sandbox
   only the encrypted copies. It removes all other fields of the answer.
3. When the sandbox sends an encrypted copy to `api2.cursor.sh`, the gateway
   writes the real token into the request.

- The encrypted copies work only through the gateway, and only while the
  `cursor` secret has the same key. The daemon does not store the tokens.
- The sandbox can see the claims of a session token, for example its end
  time and the ID of your account. Cursor CLI reads them.
- The gateway refuses the requests that make or read other credentials of
  your account, for example a new API key. The error is "Sandpit does not
  let a sandbox make or read other credentials of the account".

### Two services for one host

When two services of a sandbox bind the same host, for example `github` and
`copilot` for `api.github.com`, only one of them writes its value into a
request. The gateway selects the owner of each request:

1. The owner is the first service whose placeholder is in the request: in
   a header that the service owns (also in the decoded user name and
   password of `Authorization: Basic`), or in the query parameter of the
   service.
2. If no placeholder is in the request, the owner is the first service
   with a secret, in the order of the services of the agent.

A service that its placeholder selects never gets the secret of the other
service, also when it has no secret of its own. The other service does not
write its value, and the request is not misuse.

For the `copilot` agent, the order is `github`, `copilot`:

- A request with the `GH_TOKEN` placeholder, for example from `gh`, gets
  the `github` token.
- A request with the `COPILOT_GITHUB_TOKEN` placeholder, from Copilot CLI,
  gets the `copilot` token.
- A request with no placeholder gets the `github` token. If the `github`
  service has no secret, it gets the `copilot` token.

### Git over HTTPS

Git needs no credential helper in the sandbox. The gateway adds the GitHub
token to each request to `github.com`. To limit the token to some
repositories, add an HTTP rule. See
[HTTP method and path rules](network-policy.md#http-method-and-path-rules).

When GitHub refuses the token, for example because it expired, a clone or a
fetch of a public repository still works. GitHub answers HTTP 401 to each
request with a bad token, also for a public repository. The gateway then
sends the read again one time with no token. The record in the policy log
tells you this. A push and a private repository still fail.

The daemon copies `user.name` and `user.email` from your host Git
configuration into the sandbox.

### Git over SSH

The sandbox has no SSH keys of the host. To use Git over SSH, turn on SSH
agent forwarding for the sandbox. Outbound SSH also needs a network rule,
for example `github.com:22`. See [SSH agent forwarding](#ssh-agent-forwarding).

## Set a secret

1. Set a secret for all sandboxes:

   ```console
   $ sandpit secret set anthropic
   ```

2. Type or paste the value when the command asks for it. The command does
   not show the value.

The command checks the name first. For a name that is almost the name of a
service, it tells you the correct name. It warns you when the value does not
look like a key of the service, for example when you paste an OpenAI key for
`anthropic`.

To let the daemon ask the service if the value works, add `--verify`:

```console
$ sandpit secret set github --verify
```

See [Check a secret](#check-a-secret).

To set a secret for one sandbox only, give the sandbox name:

```console
$ sandpit secret set github --sandbox claude-my-app
```

A secret has a scope: `global`, the name of a sandbox, or an
[account](#accounts). A sandbox secret wins over a global secret and over the
secret of an account. `sandpit rm NAME` removes the sandbox secrets and
the sandbox custom secrets of that sandbox. It also cancels the OAuth logins
on the host for that sandbox. A create that fails does the same.

## Accounts

An account is a second secret for the same service, with a name. For
example, you have a private GitHub token and one for your work.

1. Set the secrets of the account:

   ```console
   $ sandpit secret set github --account work
   $ sandpit secret set anthropic --account work
   ```

2. Make a sandbox that uses the account:

   ```console
   $ sandpit run claude --account work
   ```

- `--account work` applies to each service for which the account has a secret
  when you make the sandbox. The other services use the global secret.
- To select an account for one service, give `--account SERVICE=NAME`, for
  example `--account github=work`. Give the option again for each service.
- The sandbox never uses the global secret of a service that has an account.
  When you remove the secret of the account, the sandbox has no secret for
  this service.
- The accounts of a sandbox do not change. `sandpit inspect NAME` shows them.
- `secret login`, `secret verify`, `secret import`, `secret import-env` and
  `secret rm` also take `--account`.
- An account has only built-in services. It has no custom secrets and no kit
  secrets.
- The name of an account has 1 to 32 lower case letters, digits and `-`. It
  starts with a letter or a digit. The API uses the scope `account_NAME`.

## List and remove secrets

```console
$ sandpit secret ls
$ sandpit secret rm anthropic
```

`sandpit secret ls` shows the names, the scopes, the kinds, the guest
variables and the hosts, never the values. No command and no API endpoint
returns a secret value. For a custom secret, `sandpit secret rm` also
removes the definition.

| Kind | Secret |
| --- | --- |
| `service` | A value of a built-in service, for example an API key. |
| `custom` | A custom secret. See [Custom secrets](#custom-secrets). |
| `oauth` | An OAuth login. See [OAuth logins](#oauth-logins). |

For an OAuth login, the `EXPIRES` column shows when the access token
expires, for example `in 7 hours`. The daemon refreshes the token before
that time. `expired` tells you that the access token has expired. The
gateway refreshes it at the next request of the agent. `login needed` tells
you to log in again.

For a secret that gets its value from a credential helper, the `STORE`
column shows `helper:<name>`. See [Credential helpers](#credential-helpers).

The `STATE` column shows what the daemon knows about the value since its
start:

| State | Meaning |
| --- | --- |
| `ok` | The service accepted the value in a check, or the credential helper gave the value. |
| `refused` | A server refused the value, for example with HTTP 401. |
| `helper failed` | The credential helper did not give the value. |
| `login needed` | The refresh of the OAuth login failed. |
| `-` | The daemon does not know. |

For each secret that does not work, the command also tells you what to do.
`sandpit doctor` has the same checks.

## Check a secret

To ask a service if it accepts the stored value, use
`sandpit secret verify`:

```console
$ sandpit secret verify github
$ sandpit secret verify anthropic --account work
```

The daemon sends one request that costs nothing, for example a request for
the list of models. The value goes only to the API host of the service. The
exit code is 0 only when the service accepts the value.

This works for `anthropic`, `copilot`, `github`, `google`, `groq`, `mistral`,
`openai`, `openrouter` and `xai`. It does not work for `aws`, `kiro`, custom
secrets and OAuth logins.

### When a server refuses a secret

When a server refuses a credential that the gateway wrote, for example
because the key expired:

- The agent gets the answer of the server.
- `sandpit policy log` tells which secret the server refused, and the
  command that sets a new value.
- `sandpit secret ls` shows `refused`.
- You get an alert of the kind `credential-rejected`, at most one each 5
  minutes for the same value.

The mark goes away when a server accepts the secret, or when you set a new
value. The marks are in the memory of the daemon.

## Import the keys of this computer

`sandpit secret import` finds the API keys that you have on this computer
already, and copies them into the store. `sandpit setup` does the same as
one of its steps. In a terminal, the command asks for each key:

```console
$ sandpit secret import
Import anthropic from the variable ANTHROPIC_API_KEY? [Y/n]
Secret anthropic is set for global in the keychain store.
```

To see what the command finds, with no change, use `--dry-run`. To import
the keys in a script, give the names of the services, or `--all`:

```console
$ sandpit secret import --dry-run
$ sandpit secret import anthropic openai
$ sandpit secret import --all
$ sandpit secret import --env-file ~/keys/.env --account work --all
```

The command looks in these places, in this order. The first key that it finds
for a service counts:

| Place | Services |
| --- | --- |
| The `.env` files that you give with `--env-file`. The command never looks for such a file itself. | All |
| The variables of the [built-in services](#built-in-services) in your shell. For `aws`, the three variables of the key. | All |
| `auth.json` of Codex in `$CODEX_HOME` or `~/.codex`, when Codex uses an API key. | `openai` |
| `auth.json` of OpenCode in `~/.local/share/opencode`, for each provider with an API key. | The services of the agents |
| The GitHub CLI: `gh auth token`. | `github`, and `copilot` when you give that name |

- No command shows a value or a part of it. The command shows only the name
  of the service and the place.
- A secret that is set already stays. To replace it, answer `y` or give
  `--force`. A secret that gets its value from a
  [credential helper](#credential-helpers) always stays.
- Give only a `.env` file that you trust. An agent can write a key of an
  attacker into a `.env` file of its workspace. Your requests then go to the
  account of the attacker. A value that uses another variable or a command is
  not a key.
- The token of `github` gives the agents all rights that the token has on
  GitHub. Thus the default answer for `github` is no, and `sandpit setup
  --yes` does not import it. `--all` imports it. A fine-grained token with
  access to one repository is safer. To limit the sandbox too, see
  [One repository on GitHub](network-policy.md#one-repository-on-github).
- The command does not copy an account login of an agent, for example a
  Claude, ChatGPT or Google account. The refresh token of such a login can
  change at each use. With a copy, the agent on your computer or the
  sandboxes can lose the login. The command tells you about the login. Then use
  [`sandpit secret login`](#oauth-logins).

The organisation policy can turn the import off. See
[Organisation policy](org-policy.md).

## Copy a secret from your shell

The daemon never reads secrets from the shell environment. To copy a value
from one variable of your shell into the store one time, use
`sandpit secret import-env`:

```console
$ sandpit secret import-env ANTHROPIC_API_KEY
```

The CLI reads the variable and sends the value to the daemon. It finds the
service from the name of the variable. For a variable with another name,
give the service:

```console
$ sandpit secret import-env MY_TOKEN --service github
```

After that, you can remove the variable from your shell.

For the `aws` service, `import-env` reads the three variables of an AWS key
together. See [Amazon Bedrock](#amazon-bedrock).

## Give a sandbox environment variables

`sandpit run`, `sandpit create` and `sandpit exec` have options for
variables that are not secret:

| Option | What the sandbox gets |
| --- | --- |
| `-e NAME=VALUE` | The variable with this value. |
| `-e NAME` | The variable with the value that it has in your shell. |
| `--env-file FILE` | The variables of a file. |

```console
$ sandpit run claude -e LOG_LEVEL=debug -e CI --env-file dev.env
```

An env file has the format of `docker run --env-file`:

```text
# A comment.
LOG_LEVEL=debug
REGION
```

- Each line has `NAME=VALUE`, or only `NAME` to take the value of your shell.
- The value is the rest of the line as it is. Quotes are a part of the value.
  The CLI shows a warning for a value with quotes.
- A value of `-e` wins over a value of a file. A later file wins over an
  earlier file.
- When a variable is not set in your shell, the sandbox does not get it, and
  the CLI shows a warning.
- The CLI reads the file on your computer, also for a remote host.
- An env file has at most 1 MiB, and a sandbox has at most 256 variables.

`-e NAME` and `--env-file` never copy a credential. When a name is a variable
of a [built-in service](#built-in-services) or of a
[custom secret](#custom-secrets), the command stops:

```text
Error: ANTHROPIC_API_KEY (from line 2 of dev.env) is a variable of the credential service anthropic, so the sandbox must not get its value
```

Remove the line, and store the value on the host with `sandpit secret set`.
Other values of the file go into the sandbox, and each program in the
sandbox can read them. So do not use a file with the passwords of your
project.

The variables of `run` and `create` are fixed when the command makes the
sandbox.

## OAuth logins

Claude Code, Codex and Gemini CLI can use an account in place of an API key:
a Claude account for Claude Code, a ChatGPT account for Codex, and a Google
account for Gemini CLI. With an OAuth login, the real tokens stay on the
host, in the secret store. The sandbox gets only placeholder tokens. The
gateway writes the real access token into the requests to the API host of
the provider. The daemon refreshes the tokens on the host.

A Google login works only with a licence. See
[Google accounts and Gemini CLI](#google-accounts-and-gemini-cli).

| Service | Agent | Methods on the host | API host | Token hosts |
| --- | --- | --- | --- | --- |
| `anthropic` | `claude` | `browser`, `manual` | `api.anthropic.com` | `platform.claude.com`, `console.anthropic.com` |
| `openai` | `codex` | `browser`, `device` | `chatgpt.com` | `auth.openai.com` |
| `google` | `gemini` | `browser`, `manual` | `cloudcode-pa.googleapis.com`, `oauth2.googleapis.com` | `oauth2.googleapis.com` |

For `google`, `oauth2.googleapis.com` is a token host and an API host.
Its token endpoint gets no token. Its token information endpoint
(`/tokeninfo`), which Gemini CLI uses to check the access token, gets the
real token.

The `LOGIN` column of `sandpit services` shows the services that have a
login, and their methods. The other services take only a value.

You can log in on the host or in the sandbox. A login on the host is
better: it works for all sandboxes, and it needs no browser URL from the
sandbox.

### Google accounts and Gemini CLI

Since 18 June 2026, Google accepts Gemini CLI only with one of these
credentials:

- a Google login of an account that has a Gemini Code Assist Standard or
  Enterprise licence,
- a paid Gemini API key.

The free plan (Gemini Code Assist for individuals), Google AI Pro and
Google AI Ultra do not work with Gemini CLI any more. The login itself can
succeed, but Google then refuses the requests of Gemini CLI. See the
[announcement of Google](https://developers.googleblog.com/an-important-update-transitioning-gemini-cli-to-antigravity-cli/).

If your account has no such licence, set a paid API key:

```console
$ sandpit secret set google
```

`sandpit secret login google` shows this condition before you log in.

### Log in on the host

1. Start the login:

   ```console
   $ sandpit secret login anthropic
   ```

2. Sign in on the page of the provider.
3. Wait until the CLI shows that the secret is set:

   ```console
   Secret anthropic is set for global with an OAuth login (account you@example.com).
   ```

The login goes to the global scope. To log in for one sandbox only, give
the sandbox name:

```console
$ sandpit secret login openai --sandbox codex-my-app
```

A login replaces the secret of the service in its scope, also an API key.
`sandpit secret set SERVICE --oauth` does the same as
`sandpit secret login SERVICE`.

| Method | What you do |
| --- | --- |
| `browser` | The CLI opens the page of the provider in a browser on the host. After the sign-in, the page sends the browser to a loopback port of the host, where the daemon gets the code. |
| `manual` | You open the URL in a browser on any computer. After the sign-in, the page shows a code. You paste the code when the CLI asks for it. |
| `device` | You open the page of the provider on any computer. You type the code that the CLI shows. |

- The default method is `browser`. In an SSH session, the default is
  `manual` for `anthropic` and `google`, and `device` for `openai`. On
  Linux with no `DISPLAY` and no `WAYLAND_DISPLAY`, the default is also
  `manual` or `device`.
- To select a method, give `--method`, for example
  `sandpit secret login openai --method device`.
- To get the URL and not open a browser, give `--no-browser`.
- The CLI opens the URL with the program of the setting
  `oauth.open_command`. When the setting is empty, the CLI uses `BROWSER`,
  `xdg-open`, `open` or `rundll32`. See [Settings](configuration.md).
- A browser login listens on a loopback port of the host for the redirect
  of the provider. `anthropic` and `google` use a free port. `openai` uses
  port 1455, or port 1457 when 1455 is in use. When both ports are in use,
  the login fails. Stop the program that uses the port, or use the `device`
  method.
- For a manual login of `anthropic`, the page shows the code and the state
  value of the login. For a manual login of `google`, the page shows only
  the code. Copy all of the text that the page shows. The PKCE verifier of
  the login binds the code to the login.
- For a manual login, the CLI asks for the code with no echo. In a
  terminal, it asks again after a code that is not valid, at most 3 times.
- When stdin is not a terminal, the CLI reads the code from the first line
  of stdin. With `--no-input` in a terminal, a manual login fails.
- The CLI waits for the login for at most 10 minutes. To change this time,
  give `--timeout`, for example `--timeout 15m`. With `--timeout 0`, only
  the time limit of the daemon applies.
- The daemon stops a browser or manual login after 10 minutes, and a device
  login after 15 minutes.
- Press Ctrl-C to cancel the login. The CLI then also cancels the login on
  the daemon.
- A new login for the same scope and service cancels a login that still
  waits. The daemon runs at most 16 logins on the host at the same time.
- With `--format json`, the CLI writes the login operation as one JSON line
  when the login starts, and again when it is complete. The steps go to
  stderr.

The API starts a login with `POST /v1/secrets/{scope}/{name}/login`. The
[OpenAPI file](api.md#the-openapi-file) describes the request.

### Log in in the sandbox

The agent can also log in itself in the sandbox, for example with `/login`
in Claude Code, with `codex login` in Codex, or with `/auth` in Gemini
CLI. The agent opens the login URL with the browser shim of Sandpit.

The sandbox gets the variable
`BROWSER=/run/sandpit-browser/sandpit-browser` when the setting
`oauth.browser_shim` is on. It is on by default. The shim sends each URL
that a program in the sandbox opens to the daemon.

1. The agent opens the login URL of its provider with the shim.
2. The daemon checks the URL. A login URL of a service of the sandbox opens
   in a browser on the host when the network policy allows its host.
3. When the URL has a loopback redirect, the daemon first forwards the same
   port of the host to the sandbox. The redirect of the browser then
   reaches the agent.
4. The agent sends the code to the token endpoint of the provider. The
   gateway does the exchange, keeps the real tokens and gives the agent
   placeholder tokens.

- With the setting `credentials.only_injected`, an agent cannot log in in the
  sandbox. The agent then gets the error `access_denied`. See
  [Keys that are not yours](network-policy.md#keys-that-are-not-yours).
- A login in the sandbox goes to the scope of that sandbox, never to the
  global scope. An API key of the service in the scope of the sandbox
  blocks the login. The agent then gets the error `access_denied`.
- A sandbox has at most 2 open redirect forwards. A forward closes
  60 seconds after the login, after 10 minutes with no login, or when the
  sandbox stops.
- When another program uses the host port of the redirect, the URL does
  not open. For example, a login of Codex on the host uses port 1455.
- When no program on the host can open the URL, the shim writes a message
  and the URL to stderr. Open the URL in a browser on the host.
- When the daemon refuses a login URL, the shim writes the reason and the
  command for a login on the host, for example
  `sandpit secret login anthropic`. Some agents hide the output of the
  shim. So the guest agent also shows this message in the terminal of the
  agent after 4 seconds.
- A new version of an agent can ask for a scope that Sandpit does not know.
  The login URL still opens, and the daemon log names the scope. The page
  of the provider shows the permissions.
- A sandbox can send at most 5 URLs in each minute.
- Other URLs, and login URLs of hosts that no rule allows, need an
  approval. See [Approvals of URLs](network-policy.md#approvals-of-urls).
- After the login, the daemon sends the agent files with the new
  placeholders to the sandbox.

In a manual or device login of the agent, you type the code in the agent.
The gateway also does the token exchange of these logins.

Gemini CLI uses its manual login in a sandbox, because the sandbox has no
display:

1. Gemini CLI shows the login URL.
2. Open the URL in a browser on the host, and sign in.
3. Copy the code that the page of Google shows.
4. Paste the code in Gemini CLI.

After this login, Gemini CLI asks `www.googleapis.com` for the account
with the access placeholder. No agent rule allows that host, and the login
does not bind it. So the network policy refuses the request. When approvals
are on, the gateway asks you first. You can deny the request. When a rule
allows the host, Google gets only the placeholder and refuses the request.
The gateway never writes the real token into a request to that host.
Gemini CLI continues, and the daemon writes the account to
`~/.gemini/google_accounts.json`. A login on the host does not cause this
request.

### Placeholders and agent files

At each start, a sandbox gets placeholder tokens of the login in the files
of its agent. The real tokens never go into the sandbox.

| Agent | Files |
| --- | --- |
| `claude` | `~/.claude/.credentials.json` (mode 0600), and the key `oauthAccount` in `~/.claude.json` |
| `codex` | `~/.codex/auth.json` (mode 0600) |
| `gemini` | `~/.gemini/oauth_creds.json` (mode 0600), the auth type `oauth-personal` in `~/.gemini/settings.json`, and the account in `~/.gemini/google_accounts.json` |

With an API key and no login, Codex and Gemini CLI also need a value in
their files. Sandpit writes the placeholder of the key into
`~/.codex/auth.json`, and the auth type `gemini-api-key` into
`~/.gemini/settings.json`. See
[First start of an agent](configuration.md#first-start-of-an-agent).

- The files go to the home folder of the agent user. Sandpit does not
  follow `CLAUDE_CONFIG_DIR` or `CODEX_HOME`.
- Each object of a login that Sandpit writes for `claude` and `codex` has the
  key `"sandpit_placeholders": true`. When a key holds a value that Sandpit did
  not write, the guest agent keeps the file. An example is a login or an
  API key that you made in the sandbox.
- When you replace an API key with a login, or a login with an API key,
  Sandpit also replaces its value in the file of Codex.
- The files of `gemini` have no such key. Sandpit writes a key of these
  files only when the file does not have the key. So a login that you made
  in the sandbox stays.
- For `gemini`, Sandpit also sets the auth type at each start. After a Google
  login, Gemini CLI uses the login. After you set an API key in its place,
  Gemini CLI uses the key. Another auth type that you selected in Gemini CLI
  stays, for example Vertex AI.
- A running sandbox gets new files at once after a login on the host, or
  after you set an API key. An agent reads the files at its start. A stopped
  sandbox gets the files at its next start.
- With a login, the sandbox gets no `ANTHROPIC_API_KEY`, `OPENAI_API_KEY`,
  `GEMINI_API_KEY` or `GOOGLE_API_KEY` variable for that service.
- The access placeholder of `anthropic` starts with
  `sk-ant-oat01-sandpit`. The placeholders of `openai` are JSON Web Tokens
  with the real header and claims and a placeholder signature. Codex can
  then read the claims, and the expiry is the same as the real token.
- The access placeholder of `google` starts with `ya29.sandpit`, and its
  refresh placeholder starts with `1//sandpit`.

### Token refresh

The daemon refreshes the tokens on the host:

- The gateway refreshes a login when its access token expires within
  1 minute. While the access token works, the request continues and the
  refresh runs in the background.
- For each login, the daemon makes at most one refresh at a time, and at
  most one in each 30 seconds.
- When the agent asks for a refresh, the host answers. The daemon refreshes
  the login when it expires within 5 minutes. The agent gets new
  placeholders. A placeholder refresh token never goes to the provider.
- For `google`, the refresh placeholder stays the same after a refresh,
  because Gemini CLI keeps its first refresh token. Google also keeps the
  refresh token of a login.
- A refresh request with a refresh token that the sandbox did not get from
  Sandpit gets 400 `invalid_grant`.
- Each refresh on the host sends an `oauth.refresh` event.
- When the provider refuses the refresh token, you must log in again. The
  daemon sends the alert `oauth-needs-login` with the command to run.
  `sandpit secret ls` shows `login needed` in the `EXPIRES` column. The
  daemon tries no refresh until a new login replaces the old one.
- When the stored login is not valid, requests to the API host fail with
  an error that tells you to log in again. Requests to a token host
  continue with no token, so that the agent can log in in the sandbox.

To log in again, run the same `sandpit secret login` command.

### Blocked OAuth endpoints

The gateway blocks the requests that could give the sandbox a real token
or an API key:

| Request | Answer |
| --- | --- |
| `POST api.anthropic.com/api/oauth/claude_cli/create_api_key` (makes an API key) | 403 `access_denied` |
| A token exchange, for example Codex asks for an API key with its ID token | 400 `unsupported_grant_type` |
| Another grant type | 400 `unsupported_grant_type` |
| A code exchange with the client ID of another program | 400 `invalid_client` |

- Each blocked request has a record in the policy log with the decision
  `deny` and the rule `builtin:oauth-blocked`.
- A revoke request of the agent gets a local answer. The daemon forgets the
  placeholders of the sandbox. It revokes and removes only a login that the
  agent made in the sandbox.
- With an `openai` login, `api.openai.com` gets no token. The gateway
  blocks an `openai` placeholder sent there.
- With a `google` login, `generativelanguage.googleapis.com` gets no token.
  The gateway blocks a `google` placeholder sent there. The other Google
  hosts also get no token.
- Each placeholder of a login is misuse outside the hosts of its provider.
  See [Misuse blocks](#misuse-blocks).

### Network rules for a login

The `claude`, `codex` and `gemini` agents have the network rules of the
login hosts.
See [Agent rules](network-policy.md#agent-rules). A sandbox keeps the rules
of its create. A sandbox that you made with an earlier version of Sandpit
does not have these rules. Make the sandbox again, or add the rules:

```console
$ sandpit policy allow network claude.com:443 platform.claude.com:443 console.anthropic.com:443 --sandbox claude-my-app
$ sandpit policy allow network auth.openai.com:443 chatgpt.com:443 --sandbox codex-my-app
$ sandpit policy allow network accounts.google.com:443 oauth2.googleapis.com:443 cloudcode-pa.googleapis.com:443 --sandbox gemini-my-app
```

A `codex` sandbox needs `chatgpt.com` also for a login on the host, because
Codex sends its requests there with a ChatGPT login. A `gemini` sandbox
needs `cloudcode-pa.googleapis.com` and `oauth2.googleapis.com` also for a
login on the host, because Gemini CLI sends its requests there with a
Google login.

### Remove a login

```console
$ sandpit secret rm openai
```

`sandpit secret rm` removes the tokens from the host. For `openai`, the
daemon also asks the provider to revoke the tokens, for at most 15 seconds.
It removes the tokens also when the revoke fails. For `anthropic` and
`google`, the daemon sends no revoke request. To end a Google login, remove
the access of Gemini CLI in your Google account. `sandpit rm NAME` removes
the logins in the scope of the sandbox.

### Claude Code with a Claude account

Sandpit starts Claude Code with these variables. They keep the agent to its
API host, `api.anthropic.com`:

| Variable | What it does |
| --- | --- |
| `DISABLE_AUTOUPDATER=1` | Claude Code does not update itself. A new version comes with the template. |
| `CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1` | Turns off the telemetry, the error reports, the `/feedback` command and the feature flags. |
| `CLAUDE_CODE_DISABLE_OFFICIAL_MARKETPLACE_AUTOINSTALL=1` | Claude Code does not download the official plugin marketplace at its first start. |
| `CLAUDE_CODE_PLUGIN_PREFER_HTTPS=1` | Claude Code gets the plugins that you add with HTTPS, not with SSH. |
| `ENABLE_CLAUDEAI_MCP_SERVERS=false` | Claude Code does not use the connectors of your Claude account. |

`--env` changes a variable for one sandbox. A sandbox that exists keeps its
variables until you make it again.

What works:

- The login, all models of your account, and the web fetch tool for the
  hosts that a rule allows.
- Plugins. Add the official marketplace in the sandbox:
  `claude plugin marketplace add anthropics/claude-plugins-official`. The
  `balanced` preset allows `github.com`.

What does not work, or needs a variable:

- **Connectors** of your Claude account, for example for mail and files.
  They are off, because they act outside the sandbox: an agent with a
  hostile instruction can then read your mail. To use them in one sandbox,
  start it with `--env ENABLE_CLAUDEAI_MCP_SERVERS=true`.
- **Features that need the feature flags**, for example `/restart`, channels
  and the sync of your skills. To turn the flags on, start the sandbox with
  the empty value `--env CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=`. Claude
  Code reads `0` and `false` as on. The telemetry is then on too, and Claude
  Code also asks for `downloads.claude.ai`. It works when you deny that
  host.
- **Remote Control.** Sandpit does not support it. It needs the feature
  flags or `DISABLE_TELEMETRY=1` in place of
  `CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC`. But the gateway writes the
  access token of your login into each request to the API, also into a
  request that has another token from the provider. Remote Control can fail
  because of this.

These statements come from the documentation of Claude Code and from a start
of the version in the template with a made-up key. The connectors and Remote
Control are not tested with a real account.

### Limits of OAuth logins

- Sandpit uses the public client IDs of Claude Code, Codex and Gemini CLI,
  and the public client secret of Gemini CLI. When a provider changes its
  login, a new version of Sandpit can be necessary. Until then, use an API
  key.
- Since 18 June 2026, the Google login of Gemini CLI works only with a
  Gemini Code Assist Standard or Enterprise licence. For a personal Google
  account, use the `antigravity` agent or a paid API key. See
  [Gemini CLI and personal Google accounts](agents.md#gemini-cli-and-personal-google-accounts).
- The `antigravity` agent cannot use the Google login of Sandpit. It logs in
  by itself, and its tokens stay in the sandbox. See
  [Antigravity](agents.md#antigravity).
- Only the `claude`, `codex` and `gemini` agents get agent files. Other
  agents, for example `opencode`, get no variable for a service with a
  login. Give such a sandbox an API key in its own scope.
- The daemon refuses an access or ID token of more than 16 KiB, a refresh
  token of more than 4 KiB, and a login record of more than 64 KiB.
- The daemon does not open a browser for a login on the host. The CLI
  opens it, so a login with the `browser` method needs the CLI and the
  daemon on the same computer.

## Custom secrets

A custom secret is a secret of your own for one or more hosts, for example the
API key of a service that has no built-in service. The sandbox gets a random
placeholder. The gateway writes the real value only into HTTPS requests to
these hosts, and by default only into the headers.

To make a custom secret:

1. Run `sandpit secret set-custom` with the name, the host and the guest
   variables:

   ```console
   $ sandpit secret set-custom stripe --host api.stripe.com --env STRIPE_API_KEY --prefix sk_test_
   ```

2. Type or paste the value when the command asks for it. The command does
   not show the value.

3. If the command warns that the network policy does not allow the host,
   add a rule:

   ```console
   $ sandpit policy allow network api.stripe.com
   ```

   To add the rule with the secret, give `--allow` in step 1.

4. If the command names a running sandbox, start the agent of that sandbox
   again. See
   [New credentials and running sandboxes](#new-credentials-and-running-sandboxes).

To give the value on stdin, add `--value-stdin`:

```console
$ pass show stripe | sandpit secret set-custom stripe --host api.stripe.com --value-stdin
```

### The definition

The definition of a custom secret has these parts:

| Part | Option | Rules |
| --- | --- | --- |
| Hosts | `--host` | From 1 to 32 host names or IP addresses, each with an optional `:PORT`, for example `api.stripe.com` or `jira.example.com:8443`. Give the option one time for each host. With no port, the host gets the value on all ports. See [Hosts with a wildcard](#hosts-with-a-wildcard). |
| Places | `--in` | The places of a request that get the value: `header`, `query` and `body`. The default is `header`. See [Places of a custom secret](#places-of-a-custom-secret). |
| Guest variables | `--env` | Each name matches `[A-Z_][A-Z0-9_]*`. Give the option one time for each variable, or separate the names with commas. At most 32 variables. With no `--env`, the variable is the name in upper case, with `_` for each `-` and `.`. For example, `my-token` gives `MY_TOKEN`. |
| Prefix | `--prefix` | The start of the placeholder: at most 32 of `A-Z`, `a-z`, `0-9`, `.`, `_`, `~` and `-`. The default is `sandpit-cs-`. Use a prefix when a tool checks the start of the key. |
| Scope | `--sandbox` | `global` (the default), or the name of a sandbox that exists. |

Give the host as it is in the URL of the requests. A secret for an IP address
is only for a URL with this address, and not for a name that leads to it. The
gateway checks the certificate of the server. For a URL with an IP address,
the certificate must have this address as a subject alternative name. When the
certificate is from a CA of your company, give the CA with the setting
[`network.upstream_ca_file`](configuration.md#keys). Else the gateway
refuses the request with the status 502, and the value does not leave it.

These guest variables are reserved, and a custom secret cannot use them:
`PATH`, `HOME`, `SSH_AUTH_SOCK`, `HTTP_PROXY`, `HTTPS_PROXY`, `NO_PROXY`,
`ALL_PROXY`, `NODE_EXTRA_CA_CERTS`, `SSL_CERT_FILE`, `SSL_CERT_DIR`,
`REQUESTS_CA_BUNDLE`, `CURL_CA_BUNDLE`, `GIT_SSL_CAINFO`, and all names that
start with `SANDPIT` or `LD_`.

The name of a custom secret has 1 to 128 letters, digits, `.`, `_` and `-`.
It starts with a letter or a digit. It cannot be the name of a built-in
service. The value must have at least 8 bytes, with no white space at the
start and the end. The gateway cannot find a shorter value in requests and
responses.

The placeholder is the prefix and 32 random characters (`A-Z`, `a-z` and
`0-9`). These characters need no escape in a URL, in a form or in JSON, so
the placeholder is the same text in each place. Each sandbox gets a
different placeholder. The placeholder stays the same when the sandbox
restarts.

The daemon keeps the definitions in `custom-secrets.json` in the config
folder, with no values. The values stay in the secret store. See
[Files](configuration.md#files).

### Hosts with a wildcard

`*.example.com` is for the names with one more label, such as
`api.example.com`. `**.example.com` is for all names below `example.com`. Both
are not for `example.com` itself.

```console
$ sandpit secret set-custom tracker --host example.com --host '**.example.com'
```

Put a wildcard in quotes, because the shell also uses the character. Give the
exact names when you know them.

Each name of a wildcard gets the value, so the domain must have one owner.
`*.com` and `*.github.io` are not valid, because each person can have a name
there. For the same reason, a wildcard is not for a name below a public
suffix. For example, `**.amazonaws.com` is not for `bucket.s3.amazonaws.com`.

### Places of a custom secret

By default, the gateway writes the value only into the headers. Most APIs
take a key there. When a service needs the value in the query of the URL or
in the body, give the places:

```console
$ sandpit secret set-custom tracker --host api.example.com --in header,body
```

Give only the places that the service needs. A server stores many bodies, for
example a comment, an issue or a file. When the gateway writes the value into
a body, an agent can write the value into such a text and read it again, or
let other people read it.

A request that has the placeholder only in another place cannot work. The
gateway blocks it with the rule ID `builtin:credential-place`. The page of the
block has the command that adds the place and keeps the value:

```console
$ sandpit secret set-custom tracker --in header,body --keep-value
```

When the placeholder is also in a place of the secret, the request goes. The
other placeholder stays as it is. So a chat with a model can contain the
placeholder.

A custom secret from an earlier version of Sandpit keeps all three places. To
use fewer places, change it. For example, run
`sandpit secret set-custom stripe --in header --keep-value`.

### Where the gateway writes the value

For each HTTPS request to a host of the secret, the gateway replaces the
placeholder with the value in the places of the secret:

- `header`: all header values. In an `Authorization: Basic` value, the gateway
  decodes the user name and the password, replaces the placeholder, and
  encodes them again.
- `query`: the names and the values of the query parameters.
- `body`: the body. For `application/json` and each `+json` type, the gateway
  writes the value with the escapes of a JSON string. For
  `application/x-www-form-urlencoded`, it writes the value with the escapes
  of a form. For all other types, it writes the value with no change.

The gateway does not change these parts:

- The URL path.
- The header names and the trailers.
- A body with a `Content-Encoding` other than `identity`, for example a
  compressed body. The server then gets the placeholder, and the request
  fails.

The gateway reads a body with a known length of up to 1 MiB into memory,
so the `Content-Length` stays correct. It changes a larger body, or a body
of unknown length, as a stream. Over HTTP/1.1, such a body then has chunked
transfer when the value and the placeholder have different lengths.

A header cannot have some characters, for example a new line. When the
value has such a character, a request with the placeholder in a header
fails. The body can have the value.

The gateway removes the value from the responses, also with its JSON and
form escapes. It writes the placeholder in its place. A server that sends
the value back in another form, for example in base64, can show the value
to the sandbox.

### Scopes and variables

- Each sandbox gets the custom secrets of the global scope and of its own
  scope, for all agents.
- A custom secret of a sandbox scope wins over a global custom secret with
  the same name.
- When a variable is in both scopes, the variable of the sandbox scope
  wins.
- A variable of a custom secret wins over the same variable of a built-in
  service. `sandpit secret set-custom` warns you then.
- Two custom secrets in the same scope cannot have the same variable.
- A sandbox gets the variables of a custom secret only when the secret
  has a value.
- `sandpit rm NAME` removes the custom secrets of the scope of the
  sandbox.

The daemon holds at most 1024 custom secrets.

### Change a custom secret

- To change only the value, run `sandpit secret set NAME`. The host and the
  variables stay the same. The new value has an effect at once, with no
  restart.
- To change one part of the definition, run `sandpit secret set-custom` with
  this part and `--keep-value`. The other parts and the value stay. For
  example, `sandpit secret set-custom tracker --in header,query --keep-value`
  changes only the places.
- To change the definition and the value, run `sandpit secret set-custom`
  again with no `--keep-value`. The new definition replaces the old one. With
  no `--in`, `--env` or `--prefix`, the defaults apply again. A new host and
  a new value have an effect at once. New variables and a new prefix apply at
  once to the new sessions of a running sandbox. A new prefix gives the
  sandbox a new placeholder. The gateway does not replace the old placeholder
  any more, so start the agent again.
- To remove the custom secret, run `sandpit secret rm NAME`. This removes
  the value and the definition. A program that runs keeps the placeholder,
  but the gateway then does not replace it.

## Kit credentials

A kit asks for a credential with the capability `credential@1`. This
section tells how the secret store gives the value. See
[Credentials (credential@1)](kits.md#credentials-credential1) for the
descriptor of a kit.

### Where the value comes from

- The value comes only from the secret store, by the service name of the
  request. The daemon looks in the sandbox scope first, then in the global
  scope.
- A value with fewer than 8 bytes counts as missing. For a built-in
  service, an AWS key or an OAuth record counts as missing.
- A service name that is not a built-in service gets a kit secret. Set
  it in the scope of the sandbox:

  ```console
  $ sandpit secret set acme-token --sandbox my-kit-box
  ```

  The daemon accepts the name only when a kit credential of the sandbox
  uses it. In the global scope, the name must be in a kit credential of a
  sandbox or of a kit on the host. Else `secret set` fails, as for an
  unknown name.
- A kit secret has no host and no guest variable. Only the kit credential
  with the same name sends the value, to its inject domains. `sandpit
  secret ls` shows a kit secret with the kind `custom` and no host. Remove
  it with `sandpit secret rm`.
- A custom secret (`sandpit secret set-custom`) with the name of a kit
  credential also gives the kit credential its value.
- In a sandbox with a kit credential, a custom secret with the same name
  binds no host. The guest still gets its variable, but its placeholder and
  its value are a credential misuse in each request. Only the inject rules
  and the phases of the kits decide where the value goes.

### Missing secrets

- The create warns for each kit credential with no secret.
- A start fails with the code `conflict` and the reason
  `kit_credential_missing` when a required credential of a phase that the
  start runs has no secret. The start fails before the install phase.
- A start after a complete install needs only the secrets of the runtime
  phase.
- An optional credential with no secret gets no variable and no active
  binding. The sandbox gets a warning.

### Placeholders and bindings

- The guest gets the placeholder `sandpit-kit-` and 32 letters and digits.
  It never gets the value, also when the request has no `proxyManaged`.
- The placeholder is the same in the two phases and after a restart.
- The placeholder goes into each lifecycle hook that declares the variable.
  A runtime credential also goes into the workload and each exec.
- A binding is active only in the phases of its request. The install
  bindings stop at the change to the runtime phase.
- A stop makes all kit bindings inactive. A new daemon makes the bindings
  of the current phase active again.
- `sandpit template save` removes the values and the placeholders of kit
  credentials from the template.

### Inject rules

The gateway puts the value into the requests that the inject rules of the
kit select:

- The inject rules work only over TLS.
- `header` with no `format`, or with the format `%s`, writes the value.
- `header` with `format` writes the format with the value in place of
  `%s`. `%%` is a percent sign.
- `scheme: basic` writes `Authorization: Basic` for `username:value`.
- The request loses only the header of the rule of its host.

The placeholder or the value of a kit credential is a credential misuse
in these requests:

- A request to another host.
- A request in plain HTTP.
- A request after the phase of the credential.

The gateway blocks the request with the rule `builtin:credential-misuse`.
The record names the binding `kit:SERVICE`. See
[Misuse blocks](#misuse-blocks).

### Approval of the hosts

You approve each host that gets the value of a kit credential. The
permission surface of the kits has the entry `SERVICE -> HOST` for each
inject domain, each oauth resource host and the host of the oauth token
endpoint. A grant and the kit state of a sandbox record these entries. So
a kit update that sends the value to a new host needs a new approval,
also when the service name stays the same. A create or a recreate with
such a kit asks a kit approval, or fails with the reason
`kit_approval_required`. See
[Permissions](kits.md#permissions-grants-and-approvals).

### Limits of kit credentials

| Limit | Value |
| --- | --- |
| Inject rules of a credential | 64, with one rule for each domain |
| Header name | 128 bytes |
| Format | 1024 bytes |
| User name of `scheme: basic` | 256 bytes, with no `:` |
| Guest variable name | 128 bytes |

A kit cannot inject these headers: `Host`, `Content-Length`,
`Transfer-Encoding`, `Content-Encoding`, `Connection`, `Keep-Alive`,
`Proxy-Connection`, `Proxy-Authorization`, `Proxy-Authenticate`, `TE`,
`Trailer`, `Upgrade` and `Expect`.

A kit cannot use these guest variables. The case of the letters does not
matter.

- The names that start with `SANDPIT` or `LD_`.
- The reserved names of custom secrets: `PATH`, `HOME`, `SSH_AUTH_SOCK`,
  and the proxy and CA variables. See [The definition](#the-definition).
- `HOSTNAME`, `USER`, `LOGNAME`, `SHELL`, `PWD`, `TERM`, `IS_SANDBOX`,
  `SANDBOX_NAME`, `SANDBOX_ID` and `WORKSPACE_DIR`.

Two credentials with the same variable in one phase make the create fail
with the reason `kit_invalid`.

## SSH agent forwarding

SSH agent forwarding lets programs in a sandbox use the SSH keys of the
agent on the host. Use it, for example, for `git push` over SSH or for
signed Git commits. The private keys stay in the agent on the host.
Forwarding is off by default.

With forwarding on:

- The guest gets the variable `SSH_AUTH_SOCK=/run/sandpit-ssh/agent.sock`.
  The `--env` option cannot change it. Only the agent user and root in the
  guest can connect to this socket.
- A filter agent on the host serves each guest connection. It connects to
  the agent of the host for each guest connection.
- The guest sees only the keys that you select. It can sign only with these
  keys.
- The guest cannot add, remove or lock keys. The filter also refuses
  smartcard requests and all extensions except `session-bind@openssh.com`.
- By default, each signature waits for your approval.
- Outbound SSH still needs a network rule, for example `github.com:22`.

A sandbox with no forwarding has no `SSH_AUTH_SOCK` and no agent socket.

### Turn on forwarding

1. Show the keys of the SSH agent of the host:

   ```console
   $ sandpit doctor
   ```

   The `ssh agent` check shows the socket of the agent, and a `Key:` line
   with the fingerprint, the comment and the type of each key.

2. Make the sandbox with forwarding and the key that it can use:

   ```console
   $ sandpit run claude --ssh-agent --ssh-key SHA256:uNiVztksCsDhcc0u9e8BujQXVUpKZIDTMczCvj3tD2s
   ```

3. Allow SSH to the server, for example to GitHub for this sandbox:

   ```console
   $ sandpit policy allow network github.com:22 --sandbox claude-my-app
   ```

`sandpit create` has the same options. Give `--ssh-key` one time for each
key. `--ssh-key` and `--ssh-confirm` need `--ssh-agent`, and `--ssh-agent`
needs at least one `--ssh-key`.

The SSH agent settings are fixed when the sandbox is made:

- `sandpit run` with an existing sandbox keeps its settings, and shows a
  warning when you give the SSH agent options.
- `sandpit create` with other SSH agent settings for an existing sandbox
  fails with a conflict.
- To change the settings, remove the sandbox and make it again.

`sandpit inspect NAME` shows the settings in the `SSH agent:` row.

### Select the keys

A `--ssh-key` value has one of these forms:

| Form | Example | The keys that it selects |
| --- | --- | --- |
| SHA256 fingerprint | `SHA256:uNiVztksCsDhcc0u9e8BujQXVUpKZIDTMczCvj3tD2s` | The key with this fingerprint. For a certificate, the fingerprint of the certificate or of its key. |
| Path of a public key file | `~/.ssh/id_ed25519.pub` | The keys in the file, and the keys with the path as their comment. For a path that does not end in `.pub`, the daemon reads `PATH.pub`, so the path of a private key also works. |
| Exact comment | `me@laptop` | The keys with this comment. |

- `ssh-add -l` shows the SHA256 fingerprints and the comments of the keys
  in your agent, the same as `sandpit doctor`.
- The CLI changes a path that starts with `~/`, `./` or `../` to an
  absolute path. A path that starts with `/` stays the same. All other
  values are fingerprints or comments.
- The CLI warns when the public key file of a path does not exist. The
  path then selects only a key that has the path as its comment.
- The daemon never reads a private key file. It reads only a public key
  file that is a regular file of the daemon user or of root.
- The daemon reads the public key files again for each request. A change
  of a file has an effect at once.
- A value that matches no key of the agent is not an error. The guest
  then sees fewer keys.
- A sandbox has at most 16 key values, each of 1024 bytes or less. MD5
  fingerprints are not valid.

### Approve signatures

With forwarding on, each signature waits for your approval by default.
These approvals do not depend on `approvals.enabled` in the settings.

1. List the requests that wait:

   ```console
   $ sandpit approvals
   ```

   A signature has the kind `ssh-sign`. The target names the key and the
   purpose, for example "SSH key me@laptop for login as git".

2. Allow the signature, or deny it:

   ```console
   $ sandpit approve ID
   $ sandpit deny ID
   ```

`sandpit approve` has a `--scope` option:

| Scope | Effect for a signature |
| --- | --- |
| `once` | Allows this signature only. This is the default. |
| `sandbox` | Allows all signatures with this key until the sandbox stops. A stop, a start or a restart of the daemon asks again. It adds no rule. |
| `always` | Not valid for a signature. The command fails, and the request continues to wait. |

- With no answer before `approvals.timeout` (default 30 seconds), the
  signature is denied.
- A sandbox can have at most 5 approvals that wait, for connections and
  signatures together.
- The guest supplies the purpose, the user name of a login and the server
  host key. Do not trust them fully.
- The approval also shows the guest process that connected to the socket:
  its PID in the sandbox, its command and its user. The guest agent reads
  them from the socket (`SO_PEERCRED`).

To sign with no approval, for example for an unattended run, add
`--ssh-confirm=false`:

```console
$ sandpit create claude --ssh-agent --ssh-key me@laptop --ssh-confirm=false
```

The guest can then sign with the selected keys at any time. The sandbox
gets the warning "SSH agent forwarding asks for no approval".

### Signature events

Each signature request gives an `ssh.signature` event with these fields:
`sandbox`, `fingerprint`, `comment`, `purpose`, `decision` (`allowed`,
`denied` or `failed`) and `scope`. The daemon log also records the
requests. No event, log line or error contains the data to sign or the
signature.

### The SSH agent socket of the host

The daemon never reads `SSH_AUTH_SOCK`, because that value can be old or
come from another session. It uses `ssh_agent.socket` in `settings.yaml`.
With no setting, it tries these sockets in this order, and uses the first
socket that passes the checks:

1. `$XDG_RUNTIME_DIR/ssh-agent.socket`: the ssh-agent service of systemd.
2. `$XDG_RUNTIME_DIR/gcr/ssh`: GNOME Keyring 46 and later.
3. `$XDG_RUNTIME_DIR/keyring/ssh`: older GNOME Keyring versions.
4. `$XDG_RUNTIME_DIR/gnupg/S.gpg-agent.ssh`: the GnuPG agent.
5. `~/.1password/agent.sock`: 1Password.
6. `~/.bitwarden-ssh-agent.sock`: Bitwarden.
7. On macOS only: the value of `launchctl getenv SSH_AUTH_SOCK`.

With no `XDG_RUNTIME_DIR` on Linux, the list uses `/run/user/<uid>` when
that folder exists.

The daemon does these checks for each connection to the agent:

- The path is a socket, and the daemon user owns it.
- The folder of the socket belongs to the daemon user or to root. The group
  and other users cannot write to it.
- The process that serves the socket runs as the daemon user or as root.

These checks stop a connection to a false agent of another local user.

To forward the agent of your shell, for example an agent that
`eval "$(ssh-agent)"` started:

1. Show the socket of the agent:

   ```console
   $ echo "$SSH_AUTH_SOCK"
   ```

2. Put the path in the settings:

   ```console
   $ sandpit settings set ssh_agent.socket /tmp/ssh-XXXXXXabcdef/agent.1234
   ```

The daemon reads `ssh_agent.socket` for each new guest connection, so the
change has an effect for running sandboxes too. `sandpit doctor` tells you
when the agent of your shell is not the agent that the daemon uses. When
the daemon cannot connect to the agent of the host, it closes the guest
connection.

### The SSH agent of the host on Windows

On Windows, the daemon uses named pipes, not Unix sockets. With no
`ssh_agent.socket` setting, it uses the pipe of the OpenSSH agent of
Windows, `\\.\pipe\openssh-ssh-agent`. It does not look for other pipes,
for example the pipe of Pageant. Another agent, for example 1Password, can
serve the OpenSSH pipe. To use another pipe, put its name in
`ssh_agent.socket`, for example `\\.\pipe\my-agent`.

To use the OpenSSH agent of Windows:

1. Open PowerShell as an administrator.
2. Set the agent service to start automatically:

   ```console
   > Set-Service -Name ssh-agent -StartupType Automatic
   ```

3. Start the service:

   ```console
   > Start-Service ssh-agent
   ```

4. In a usual terminal, add your key to the agent:

   ```console
   > ssh-add $env:USERPROFILE\.ssh\id_ed25519
   ```

The daemon checks the process that serves the pipe for each connection.
It accepts these processes:

- a process of the daemon user, with a token that is not restricted, not
  in an AppContainer, and of Medium integrity or higher;
- the `ssh-agent` service of Windows. It runs as LocalSystem, and its
  program must be `%SystemRoot%\System32\OpenSSH\ssh-agent.exe`. An
  OpenSSH agent from another folder, for example Program Files, does not
  pass.

The daemon usually cannot read the token of a process that runs with
administrator rights. Thus it refuses an agent of your user that runs
with administrator rights. Start the agent in a usual terminal.

Windows has no user IDs, so the daemon does not read public key files. To
select keys for a sandbox, give the fingerprint or the comment of each
key, not a file. See [Select the keys](#select-the-keys).

### Limits and risks

- The daemon serves at most 8 guest connections to the agent at the same
  time for each sandbox. More connections wait in the guest.
- If the daemon log says that the guest agent does not support SSH agent
  forwarding, restart the sandbox. The sandbox then gets the guest agent of
  the installed version.
- A program in the sandbox can use an allowed signature to log in to each
  server that the network policy allows. Select only the keys that the
  sandbox needs. Keep the approvals on. Allow SSH only to the servers that
  you need.

## Misuse blocks

The gateway checks each request that it can read: plain HTTP requests, and
requests to a host that it decrypts. It decrypts a host with a credential
binding or with an HTTP rule.

- A placeholder or a real value in the URL, a header or the body of a
  request to another host is misuse. For a custom secret, a placeholder or
  a value in a plain HTTP request to its host is also misuse.
- The gateway blocks the request.
- The policy log gets a record with the kind `credential-misuse`.
- The event stream gets an `alert` event with the kind `credential-misuse`.

A request that the network policy denies is not a misuse block, also when it
has a placeholder. The policy log gets the usual record of a denied request,
with no alert, because the request does not leave the gateway and a
placeholder has no value outside the sandbox.

The gateway blocks each misuse. It reports the first 20 requests of a
sandbox in each minute in full. It counts the others, and writes one
summary record and one alert at the end of the minute, or when the sandbox
stops. The summary has the number of requests, and the names of up to 3
services and 3 hosts. Thus a program in a sandbox cannot fill the logs of
your computer.

The record and the alert never contain the value. When a placeholder or a
real value of the sandbox is in the host name or the path of a request, the
record, the alert and the daemon log show `[redacted]` in its place. This is
true for the records of all connections and HTTP requests of the sandbox,
also for requests that the gateway allows or that a rule denies. The records
of DNS queries show the name that the sandbox asked for.

The gateway cannot read the requests to an allowed host with TLS from end to
end. A program in the sandbox can send a placeholder to such a host, and the
gateway does not see it. The placeholder has no value outside the sandbox,
and the real value is never in the sandbox.

### Another host of the same provider

Some agents ask two hosts of their provider with the same credential. For
example, Codex with an OpenAI API key can also ask `chatgpt.com` for its
list of models. Sandpit sends the API key only to `api.openai.com`, and
`chatgpt.com` gets only a ChatGPT login. This is a usual request of the
agent and not an attack, so the gateway does not send an alert for it:

- The gateway blocks the request. The host does not get the credential.
- The policy log gets a usual `deny` record (kind `network`) with the rule
  `builtin:credential-host`. The reason names the service.
- The event stream gets no `alert` event.

This applies only when each of these conditions is true:

- The service is a built-in service, for example `openai`.
- The request uses HTTPS, and the host is an API host or a token host of
  the same provider.
- The request has a placeholder in a header or in the URL, and no real
  value.

All other cases are misuse. A real value is always misuse outside its
hosts. A placeholder in the body of a request to such a host is also
misuse.

The official `codex` template turns off the refresh of the model list with
an API key, so Codex uses the model list of its version. See the
[README of the template](../templates/codex/README.md). With an earlier
image of the template or with a template of your own, Codex can print
`failed to refresh available models`. The error does not stop the work of
Codex. To remove it, set `api_key_model_discovery = false` in the table
`[features]` of `~/.codex/config.toml` in the sandbox.

## Rate limits

A rate limit stops a sandbox from using a credential too often, for example
to spend all of your API credit. Set the limits in the settings file with
the key `credentials.rate_limits`:

```yaml
credentials:
  rate_limits:
    anthropic: 100/m
    tok: 2/m
    kit:acme-token: 10/m
    mcp:search: 30/m
    "*": 1000/h
```

A limit is `N/s`, `N/m` or `N/h`, with `N` from 1 to 999999. The key is
the name of a binding:

| Key | Binding | The requests that count |
|---|---|---|
| `anthropic` | A built-in service. | Each request into which the gateway writes the value or the OAuth token of the service. A `POST` to a token endpoint of an OAuth login also counts. |
| `tok` | A custom secret. | Each HTTPS request to its host with the placeholder in a header or in the query. A request to its host with a body that is not compressed also counts, because the gateway replaces the placeholder in the body while it sends the body. |
| `kit:<credential name>` | A kit credential. | Each request into which the gateway writes the value or the token of the credential. |
| `mcp:<server>` | The credential of an MCP server (`auth` in its definition). | Each message that the MCP gateway sends to the server. The event stream of the server and the end of a session do not count. |
| `"*"` | Each binding that has no limit of its own. | As for the binding. Put `"*"` in quotes in YAML. |

How a limit works:

- Each sandbox has its own limits. Two sandboxes do not share a limit.
- One request counts once for each binding, also when the gateway writes
  the value in more than one place.
- A limit of `N/m` lets `N` requests go at once. Then it lets one request
  go each time `1/N` of a minute passes.
- A request that uses two bindings goes only when both bindings have a
  request left. Else the request takes nothing from either limit.
- A request that the gateway blocks for misuse in its URL or in its
  headers does not count. The gateway finds a misuse in the body only
  after the count, so such a request counts.
- The gateway reads the limits at each request. A new limit applies at the
  next request. To change a limit, use for example
  `sandpit settings set credentials.rate_limits.anthropic 60/m`. The
  requests that a sandbox used stay used.
- The limits are in the memory of the daemon. A restart of the daemon
  gives each binding its full limit again. The removal of a sandbox
  removes its limits.
- The registry logins of a kit (`docker-auth@1`) and the registry
  credentials of the [registry mirror](templates.md#registry-mirror) have
  no rate limit.

When a request is over the limit:

- The gateway does not send the request.
- The sandbox gets HTTP 429 (Too Many Requests) with a `Retry-After`
  header. The header gives the number of seconds until the binding has a
  request again. The page of the answer names the rule
  `builtin:credential-rate-limit`, the binding and the limit.
- The policy log gets a record with the decision `deny` and the rule
  `builtin:credential-rate-limit`. The reason names the binding and the
  limit.
- The event stream gets an `alert` event with the kind `credential-rate`.
  Its details have the sandbox, the binding, the limit and the host. A
  sandbox gets at most one such alert in each minute for each binding.
- For an MCP server, the sandbox gets the MCP error `-32003` with the rule
  in its message. The MCP session stays open. The policy log gets a record
  with the kind `mcp-call`, the decision `deny` and the rule
  `builtin:credential-rate-limit`.

No record, alert, log line or error has the value or the placeholder of a
credential. See also [Configuration](configuration.md#keys).

## Response scrubbing

The gateway removes the real values of all secrets of the sandbox from the
headers and the bodies of responses. It writes the placeholder in place of
each value. It changes the body as a stream, so large responses work.

What the gateway changes depends on the host:

- **A host with no credential binding.** The sandbox gets the response that
  the server sends. The body, `Content-Encoding`, `Content-Length` and
  `ETag` stay the same, and `Range` requests work. The gateway still
  replaces a secret value that is in the headers, or in a body with no
  compression.
- **A host with a credential binding.** The gateway sends
  `Accept-Encoding: identity` in each request, so that the server sends a
  body with no compression. If the server still sends a `gzip`, `deflate`
  or `zstd` body, the gateway decodes the body and looks for the values. A
  body with no value goes to the sandbox with no change. If the body has a
  value, the gateway replaces the value and encodes the body again. The new
  body has only the decoded text. It does not have the data that a decoder
  skips, for example a comment in a `gzip` header. The gateway also encodes a
  `deflate` body with no value again when the body has data after its end.

The gateway refuses a response of a host with a binding when it cannot
check the body. Examples are a `br` body, a part of a compressed body
(status 206), and a small body that decodes to a very large one. The
sandbox then gets the status 502 with a text that tells the cause, or the
response ends. The audit log has the same text.

The gateway checks each response alone. If a server stored a value and
supports `Range` requests, a program in the sandbox can get the two halves of
the value in two responses. So do not let the gateway write a value into a
body that a server stores. See
[Places of a custom secret](#places-of-a-custom-secret).

The gateway reads the secrets once for each request, and removes the same
values from the response. A secret that you change while a request runs
cannot reach the sandbox in the response. If the secret store does not
answer when a request starts, the gateway does not send the request, and
the sandbox gets an error response (502).

## Secret store

The daemon keeps the secrets in a secret store on the host. `sandpit doctor`
and `GET /v1/system/info` show the store that the daemon uses.

| Store | When | Where |
| --- | --- | --- |
| `keychain` | A Secret Service provider runs on your session bus, for example GNOME Keyring or KeePassXC. | Your keychain. |
| `file+systemd-creds` | No Secret Service, and `systemd-creds` works for the daemon. A daemon with no root needs systemd 256 or later (`systemd-creds --user`), because older versions encrypt only with the host key, which needs root. | `~/.config/sandpit/secrets.json`, mode 0600, encrypted with `systemd-creds`. |
| `file` | No Secret Service, and no `systemd-creds` that works for the daemon. | `~/.config/sandpit/secrets.json`, mode 0600. The file is not encrypted. |

- The keychain has no list operation. The daemon also keeps
  `~/.config/sandpit/secrets-index.json` with the names and the scopes of
  the secrets, with no values. On Windows, this file is in
  `%LOCALAPPDATA%\sandpit\config`.
- The private key of the Sandpit CA is also in the store, in the scope
  `system`. `sandpit secret ls` does not show it.
- On a headless server, the store is a file. Protect the home folder of the
  user. Do not put it in backups that other people can read. When the store
  is `file`, `sandpit secret set`, `set-custom`, `import` and `login` warn
  you, and `sandpit mcp login` too. `sandpit doctor` tells how to get a store
  that is encrypted.

A secret can also get its value from a credential helper. The value then
stays in your password manager or secret manager, and the store keeps only
a link to it. See [Credential helpers](#credential-helpers).

### The secret store on Windows

On Windows, the daemon uses these stores:

| Store | When | Where |
| --- | --- | --- |
| `keychain` | The Windows Credential Manager works in the logon session of the daemon. | Your Credential Manager, as generic credentials with the names `sandpit:<scope>/<name>`. |
| `file+dpapi` | The Credential Manager did not work when the daemon selected the store, and DPAPI works for your user. An example is an OpenSSH logon with a key, where Windows has no password for the session. | `%LOCALAPPDATA%\sandpit\config\secrets.json`, encrypted with the data protection API (DPAPI) of Windows for your user. |
| `file` | Neither the Credential Manager nor DPAPI worked when the daemon selected the store. | `%LOCALAPPDATA%\sandpit\config\secrets.json`. The file is not encrypted. |

- One Credential Manager item holds at most 2560 bytes, and a secret value
  can have 64 KiB. Sandpit stores a long value in parts of at most 1800
  bytes. The main item then holds a header, and the parts have the names
  `sandpit:<scope>/<name>#<generation>.<part>`. Do not change or remove
  these items yourself.
- The daemon keeps the store that it selected first. When it uses the
  secret file, it keeps the file also in a later session where the
  Credential Manager works. When DPAPI works in that session, the daemon
  encrypts a file that is not encrypted.
- A file that DPAPI encrypted in a logon with a password cannot be
  decrypted in a logon with a key. The daemon then does not start, and its
  log says "the secret file is encrypted with DPAPI, but DPAPI cannot
  decrypt it". Start the daemon in a session where you signed in to
  Windows with your password.
- The secret file has no access list of its own. It is in your profile
  folder, which only you, the administrators and LocalSystem can read.

## Credential helpers

A credential helper is a program on the host of the daemon that gives the
value of a secret, for example from a password manager or a cloud secret
manager. The value does not go into the secret store of Sandpit. The store
keeps only a link: the name of the helper and the key of the value in the
helper. Each kind of secret can use a helper: a built-in service, a custom
secret, and the scopes `global` and sandbox.

The daemon runs the helper on the host when the gateway or another part of
the daemon needs the value. The sandbox never runs the helper, and it gets
only the placeholder, as for a secret in the store.

### Use a helper

1. List the helpers that the daemon finds:

   ```console
   $ sandpit secret helpers ls
   NAME    VERSION   PATH
   pass    1.0       /home/me/.config/sandpit/helpers/sandpit-credential-pass
   ```

2. List the keys of a helper, if the helper can list them:

   ```console
   $ sandpit secret helpers keys pass
   ```

3. Link a secret to a key of the helper:

   ```console
   $ sandpit secret set anthropic --helper pass --key api/anthropic
   ```

The helper gives the value in the form that `sandpit secret set` takes.
For `aws`, this is the JSON of the `credential_process` format. A value of
a custom secret must have at least 8 bytes. The gateway does not use a
shorter value.

To make a new custom secret that gets its value from a helper, give
`--helper` and `--key` to `sandpit secret set-custom`:

```console
$ sandpit secret set-custom jira --host jira.example.com --helper pass --key work/jira
```

To change a custom secret that exists, use `sandpit secret set NAME
--helper HELPER --key KEY`. The definition of the custom secret stays the
same.

When you link a secret to a helper, the daemon removes the value that its
store has for the secret. A value write over a helper secret, for example
`sandpit secret set anthropic --value-stdin`, fails. To give the secret a
value again, remove the link with `sandpit secret rm NAME` first. The value
in the helper stays. `sandpit secret rm` does not run the helper, so it
also works when the helper fails. `sandpit secret login` replaces a helper
secret with the tokens of the login.

`sandpit secret helpers keys` needs the `admin` scope, because the names of
the keys can tell what the secrets are. `sandpit secret ls` shows the name
of the helper, never the key.

### The cache

The daemon keeps a value from a helper in memory for a time, so that the
helper does not run for each request:

- `--cache D` of `sandpit secret set` sets the time for one secret: `0`,
  or from `10s` to `24h`. `0` uses the setting.
- The setting `credential_helpers.cache_ttl` sets the time for the other
  secrets. The default is `5m`. `0` turns off the cache.
- A value never stays after the time `expires_at` that the helper gives.
- A failed call stays in the cache for 10 seconds, so that a helper that
  fails does not run for each request.

A new link drops the value from the cache. A new value in the password
manager has an effect after the cache time.

### When a helper fails

- When the helper has no value for the key (exit code 2), the secret counts
  as missing, as a secret with no value.
- When you link a secret with `sandpit secret set --helper`, the daemon runs
  the helper one time. When it fails, the command shows the error and returns
  exit code 1. The secret stays set.
- When the helper fails in another way, the gateway does not send the
  requests to the hosts of the secret. The sandbox gets the answer
  `502 Bad Gateway`, with the name of the secret. Requests to other hosts go
  as before.
- `sandpit secret ls` shows `helper failed` with the cause. `sandpit doctor`
  also shows it.
- When a sandbox starts while the helper fails, the sandbox gets the
  placeholder variable of the secret as usual. The requests work when the
  helper works again. You do not have to restart the sandbox. But when the
  helper has no value for the key, the sandbox does not get the variable.
- The daemon log has the error, the exit code and the start of the error
  output of the helper, with the key and the value removed.
- The daemon sends an alert of the kind `credential-helper` (see
  `sandpit system events`), at most one each 5 minutes for each secret.
  The alert tells what to do, for example to log in to the password
  manager.

Run the helper by hand to find the problem. See [The protocol](#the-protocol).

### Where the daemon finds a helper

The program of the helper `NAME` is `sandpit-credential-NAME`
(`sandpit-credential-NAME.exe` on Windows). A name has 1 to 32 lower case
letters, digits and `-`, and starts with a letter or a digit. The daemon
looks for the program in these folders, in this order:

1. The folders of the setting `credential_helpers.dirs`. The default is
   `<config>/helpers`, for example `~/.config/sandpit/helpers`.
2. The folder of the daemon program. Helpers that come with Sandpit are
   there.

The first folder that has the program gives it. The daemon runs a program
only when it is safe:

- The program is a regular file, after symbolic links.
- The program, the folder of the search, and the real folder of the program
  belong to the user of the daemon or to root (on Windows: to the user of
  the daemon, SYSTEM, Administrators or TrustedInstaller).
- The group and other users cannot write to them. A folder with the sticky
  bit, for example `/tmp`, is not safe.

When a program is not safe, the daemon does not run it, and it does not
look in the next folders. `sandpit secret helpers ls` shows the program
with no version, and the PROBLEM column tells why. The JSON output has the
reason in `problem`. To correct it, run for example `chmod go-w` on the
program and its folder.

### Built-in helpers

Sandpit comes with five helpers. Each one runs the command-line tool of a
password manager or a secret manager. Sandpit does not include the tools.
Install and log in to the tool on the host of the daemon.

| Helper | Tool | Key |
| --- | --- | --- |
| `1password` | `op read` | `op://VAULT/ITEM/[SECTION/]FIELD`, with an optional query such as `?attribute=otp` |
| `vault` | `vault kv get` | `PATH#FIELD`, for example `secret/app/db#password` |
| `aws` | `aws secretsmanager get-secret-value` | `NAME` or `ARN`, with an optional `#FIELD` for a secret that is a JSON object |
| `gcp` | `gcloud secrets versions access` | `projects/P/[locations/L/]secrets/S[/versions/V]`. The default version is `latest`. |
| `azure` | `az keyvault secret show` | `VAULT/NAME[/VERSION]`, with the name of the key vault |

For example:

```console
$ sandpit secret set openai --helper 1password --key op://Work/OpenAI/credential
```

- The packages install the helpers in `/usr/bin`, next to `sandpitd`. The
  tarball has them next to `sandpitd`.
- The `1password` helper cannot list keys. The list of the other helpers
  stops after 7 seconds or after 64 calls of the tool.
- A helper finds its tool in `PATH`, then in these folders:
  `/usr/local/bin`, `/opt/homebrew/bin`, `/snap/bin`,
  `/usr/lib/google-cloud-sdk/bin`, `~/.local/bin`, `~/bin` and
  `~/google-cloud-sdk/bin`.
- The tool reads its configuration and its login from the home folder, for
  example `~/.aws` or `~/.config/gcloud`. Other variables, for example
  `VAULT_ADDR`, `VAULT_TOKEN`, `AWS_PROFILE`, `AWS_REGION`,
  `OP_SERVICE_ACCOUNT_TOKEN`, `CLOUDSDK_CONFIG` and `AZURE_CONFIG_DIR`,
  reach the tool only when the setting `credential_helpers.pass_env` names
  them.
- The tools take the key as arguments. So, while a tool runs, the process
  list of the host shows the key. It never shows the value.
- The error text of a helper hides each part of the key. A part with fewer
  than 3 characters is hidden only where it is a full word.
- When the tool is a batch file (`.bat` or `.cmd`, for example `az` and
  `gcloud` on Windows), the helper refuses a key with one of the
  characters `"&|<>^%!()`. The exit code is `4`. The keys of the `azure`
  and `gcp` helpers cannot have these characters.

### A secret from a command

Many tools print a token. The helper `exec` runs such a tool, and the output
of the tool is the value of the secret. You do not write a helper program.

1. Add the command to the settings on the host of the daemon. Give the
   absolute path of the program, then its arguments:

   ```console
   $ sandpit settings set credential_helpers.commands.ci-token -- /usr/local/bin/get-token --scope read
   ```

2. Link a secret to the command. The key is the name that you gave the
   command:

   ```console
   $ sandpit secret set github --helper exec --key ci-token
   ```

- The daemon runs the command with no shell. So `~`, `$NAME`, pipes and
  quotes have no effect. For more than one step, write a script, and give the
  script as the command.
- The command gets the variables of a helper, and no stdin. When the tool
  needs more variables, add them to `credential_helpers.pass_env`.
- The value is the output with no line end. An empty output, an output of
  more than 64 KiB and an exit code other than 0 are errors.
- The [cache](#the-cache), the time limit and the
  [error rules](#when-a-helper-fails) of the helpers apply.
- The program must belong to the user of the daemon or to root, and other
  users must not be able to write to it.
- Do not put a secret into the arguments. The process list of the host shows
  them.
- A client on another host can link a secret to a command, but it cannot add
  or change a command.

For example, `gh auth token` prints the token of the GitHub CLI:

```console
$ sandpit settings set credential_helpers.commands.gh /usr/bin/gh auth token
$ sandpit secret set github --helper exec --key gh
```

> **Warning:** This token has wide rights. It can usually read and write each
> repository that you can, also private repositories and the repositories of
> your organisations. The agent does not see the token, but the gateway sends
> it with the requests of the agent. Use a
> [fine-grained token](https://docs.github.com/en/authentication/keeping-your-account-and-data-secure/managing-your-personal-access-tokens)
> for only the repositories of the task when you can.

### The organisation policy

An organisation policy can limit the helpers with the list `helpers` of
its constraints. The daemon then lists, links and runs only the helpers of
the list. A secret that links to another helper gets no value, and the
daemon sends an alert. When the organisation policy is not valid or has
expired, the daemon runs no helper. See `sandpit policy org show`.

### The protocol

Write your own helper for a password manager or a secret manager that has
no helper. A helper can be a script or a binary. The daemon runs it with no
shell, with one argument: the verb. The daemon writes a JSON request on
stdin, and reads a JSON answer on stdout.

| Verb | stdin | stdout |
| --- | --- | --- |
| `get` | `{"version":1,"key":"KEY"}` | `{"version":1,"value":"VALUE","expires_at":"2026-01-02T15:04:05Z"}`. `expires_at` is optional. |
| `list` | `{"version":1}` | `{"version":1,"keys":[{"key":"KEY","description":"TEXT"}]}`. `description` is optional. |
| `version` | empty | `{"version":1,"name":"NAME","helper_version":"1.0"}`. `helper_version` is optional. |

The exit code tells the result:

| Exit code | Result |
| --- | --- |
| `0` | The answer is on stdout. |
| `2` | The helper has no value for the key. |
| `3` | The helper needs a login, or the password manager is locked. |
| `4` | The helper does not accept the request, for example a verb that it does not support. |
| Another code | The helper failed. |

The rules of the protocol:

- The key goes on stdin, never on the command line, so that other users
  cannot see it in the process list.
- The answer is one JSON object with only the fields of the protocol. The
  daemon refuses an answer with other fields.
- The answer has at most 1 MiB. A value has at most 64 KiB, and `list`
  gives at most 10000 keys. A key has at most 4096 bytes.
- The daemon reads at most 4 KiB of stderr, and writes its start to the
  daemon log. Do not write the value to stderr.
- One call can take at most the time of the setting
  `credential_helpers.timeout` (default `10s`). Then the daemon stops the
  helper.
- The helper gets only these variables: `PATH`, `HOME`, `XDG_RUNTIME_DIR`,
  `DBUS_SESSION_BUS_ADDRESS` (on Windows also `USERPROFILE`, `APPDATA`,
  `LOCALAPPDATA` and `SystemRoot`), the variables of the setting
  `credential_helpers.pass_env`, and `SANDPIT_CREDENTIAL_HELPER=1`.

This helper gives one value from a file:

```sh
#!/bin/sh
# sandpit-credential-file: gives the content of ~/.tokens/KEY.
case "$1" in
get)
	key=$(sed -n 's/.*"key":"\([A-Za-z0-9_-]*\)".*/\1/p')
	[ -n "$key" ] && [ -f "$HOME/.tokens/$key" ] || exit 2
	printf '{"version":1,"value":"%s"}\n' "$(cat "$HOME/.tokens/$key")" ;;
version)
	printf '{"version":1,"name":"file"}\n' ;;
*)
	exit 4 ;;
esac
```

This example does not escape the value for JSON. Use it only for values
with no `"` and no `\`.

### Security of the helpers

- A helper runs as the user of the daemon, with the rights of that user.
  Install only helpers that you trust.
- The key never goes into a log, an event or an error message, because the
  name of a key can tell what the secret is.
- The value never goes into a log, an event or an error message. The
  sandbox gets only the placeholder.
- The daemon keeps a value only in memory, for the cache time. It never
  writes a value from a helper to a file.
- The links are in `<config>/secret-helpers.json` (mode 0600), with no
  values. When this file is not valid, the daemon does not start. Correct
  the file, or move it away to remove all links.
