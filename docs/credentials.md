# Credentials

This page explains how Sandpit keeps your API keys and tokens out of the
sandbox: the built-in services, the placeholders, the injection on the host,
the blocks for misuse, and the secret store.

## How credential injection works

Your real secrets stay on the host. The sandbox sees only placeholders. An
agent with root in the sandbox can use a secret only through the gateway,
and only with the hosts of its service. It can never read the real value.

1. You put a secret in the store, for example with
   `sandpit secret set anthropic`.
2. At start, the sandbox gets a placeholder in the variables of the service,
   for example `ANTHROPIC_API_KEY=sk-ant-sandpit-<32 random characters>`.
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
an effect at once, with no restart. A sandbox gets the placeholder of a new
service only at start, because the agent reads its variables at start.
Restart the sandbox after you set a secret for a new service.

The gateway never writes a real value into a plain HTTP request. Only
requests over TLS get real values.

## Built-in services

| Service | Guest variables | Hosts | Injection | Phase |
| --- | --- | --- | --- | --- |
| `anthropic` | `ANTHROPIC_API_KEY` | `api.anthropic.com` | `x-api-key` for an API key, or `Authorization: Bearer` for an OAuth token (a value that starts with `sk-ant-oat`) | Phase 1 |
| `openai` | `OPENAI_API_KEY` | `api.openai.com` | `Authorization: Bearer` | Phase 1 |
| `google` | `GEMINI_API_KEY`, `GOOGLE_API_KEY` | `generativelanguage.googleapis.com` | `x-goog-api-key`, and the `key` query parameter | Phase 1 |
| `github` | `GH_TOKEN`, `GITHUB_TOKEN` | `api.github.com`, `github.com` | `Authorization: Bearer` for the API, and Basic auth with the token as the password for Git over HTTPS | Phase 1 |
| `mistral` | `MISTRAL_API_KEY` | `api.mistral.ai` | `Authorization: Bearer` | Phase 1 |
| `groq` | `GROQ_API_KEY` | `api.groq.com` | `Authorization: Bearer` | Phase 1 |
| `xai` | `XAI_API_KEY` | `api.x.ai` | `Authorization: Bearer` | Phase 1 |
| `openrouter` | `OPENROUTER_API_KEY` | `openrouter.ai` | `Authorization: Bearer` | Phase 1 |
| `aws` | `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY` | Bedrock endpoints | The gateway signs the request again with SigV4 | Phase 2 |

`sandpit services` lists the services. The API lists them at
`GET /v1/services`.

An agent gets the placeholders of the services of its adapter or template.
For example, the `claude` agent gets `anthropic` and `github`. A sandbox
gets a placeholder only for a service that has a secret in the store.

### Git over HTTPS

Git needs no credential helper in the sandbox. The gateway adds the GitHub
token to each request to `github.com`. To limit the token to some
repositories, add an HTTP rule. See
[HTTP method and path rules](network-policy.md#http-method-and-path-rules).

The daemon copies `user.name` and `user.email` from your host Git
configuration into the sandbox.

### SSH

SSH agent forwarding comes in phase 2. In phase 1, the sandbox has no SSH
keys of the host. Outbound SSH also needs a network rule, for example
`github.com:22`.

## Set a secret

1. Set a secret for all sandboxes:

   ```console
   $ sandpit secret set anthropic
   ```

2. Type or paste the value when the command asks for it. The command does
   not show the value.

To set a secret for one sandbox only, give the sandbox name:

```console
$ sandpit secret set github --sandbox claude-my-app
```

A secret has a scope: `global`, or the name of a sandbox. A sandbox secret
wins over a global secret. `sandpit rm NAME` removes the sandbox secrets of
that sandbox.

## List and remove secrets

```console
$ sandpit secret ls
$ sandpit secret rm anthropic
```

`sandpit secret ls` shows the names and the scopes, never the values. No
command and no API endpoint returns a secret value.

## Copy a secret from your shell

The daemon never reads secrets from the shell environment. To copy a value
from a variable of your shell into the store one time, use
`sandpit secret import-env`:

```console
$ export ANTHROPIC_API_KEY=...        # already in your shell
$ sandpit secret import-env ANTHROPIC_API_KEY
```

The CLI reads the variable and sends the value to the daemon. It finds the
service from the name of the variable. For a variable with another name,
give the service:

```console
$ sandpit secret import-env MY_TOKEN --service github
```

After that, you can remove the variable from your shell.

## Misuse blocks

The gateway checks each request:

- A placeholder or a real value in the URL, a header or the body of a
  request to another host is misuse.
- The gateway blocks the request.
- The policy log gets a record with the kind `credential-misuse`.
- The event stream gets an `alert` event with the kind `credential-misuse`.

The record and the alert never contain the value. When a placeholder or a
real value of the sandbox is in the host name or the path of a request, the
record, the alert and the daemon log show `[redacted]` in its place. This is
true for the records of all connections and HTTP requests of the sandbox,
also for requests that the gateway allows or that a rule denies. The records
of DNS queries show the name that the sandbox asked for.

## Response scrubbing

The gateway removes the real values of all secrets of the sandbox from the
headers and the bodies of responses. It writes the placeholder in place of
each value. It changes the body as a stream, so large responses work.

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
  the secrets, with no values.
- The private key of the Sandpit CA is also in the store, in the scope
  `system`. `sandpit secret ls` does not show it.
- On a headless server, the store is a file. Protect the home folder of the
  user. Do not put it in backups that other people can read.

Credential helpers for 1Password, Vault and cloud secret managers come in
phase 4.

## Features of later phases

| Feature | Phase |
| --- | --- |
| Custom secrets with a random placeholder for one host (`sandpit secret set-custom`) | Phase 2 |
| AWS SigV4 signatures for Bedrock | Phase 2 |
| SSH agent forwarding with an approval for each signature | Phase 2 |
| OAuth logins on the host for Claude Code and Codex (`sandpit secret login`) | Phase 3 |
| Credential helpers (`sandpit-credential-<name>`) | Phase 4 |
