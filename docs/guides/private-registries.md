# Use private registries

This guide shows how to use private images and private packages, and how to
work behind a proxy of your company. The logins stay on the host. A sandbox
gets only placeholders.

## Private images for templates

The daemon pulls the template of a sandbox on the host. It uses the Docker
login of your user.

1. Log in on the host of the daemon:

   ```console
   $ docker login registry.example.com
   ```

   With no Docker on the host, another tool can write `~/.docker/config.json`.
   For example, use `podman login --compat-auth-file ~/.docker/config.json
   registry.example.com`.

2. Pull the image, and use it:

   ```console
   $ sandpit template pull registry.example.com/team/tools:1
   pull: pulled registry.example.com/team/tools:1 (953b078c9cf7)
   $ sandpit run claude --template registry.example.com/team/tools:1
   ```

With no login, the pull stops with this error:

```text
Error: cannot pull the template registry.example.com/team/tools:1: the repository does not exist, or it needs a login: ...
Hint: Check the name. For a private repository, log in to the registry on the daemon host (docker login), then try again.
```

Docker in the sandbox can pull the same images through the
[registry mirror](../templates.md#private-images-and-host-credentials). Each
sandbox can then read each private image that you can pull. To turn this off,
set `mirror.host_credentials` to `false`.

## Private packages

A package manager in the sandbox sends the token of your registry. Give it a
placeholder with a [custom secret](../credentials.md#custom-secrets). The
gateway writes the real token into the requests to this host.

1. Make the secret, and allow the host. The command asks for the token:

   ```console
   $ sandpit secret set-custom npm-registry --host npm.example.com --env NPM_TOKEN --allow
   ```

   Use the name of the host, and not its IP address.

2. When the name resolves to a private address, for example `10.1.2.3`, also
   allow the address:

   ```console
   $ sandpit policy allow network 10.1.2.3:443
   ```

3. A sandbox gets a new variable at its next start. Restart a sandbox that
   runs:

   ```console
   $ sandpit restart claude-my-app
   ```

4. Tell the package manager to use the variable. The next sections show how.

### npm, pnpm and Yarn 1

Put these lines into the `.npmrc` of the project. npm replaces
`${NPM_TOKEN}` itself, so the file has no secret:

```text
@my-org:registry=https://npm.example.com/
//npm.example.com/:_authToken=${NPM_TOKEN}
```

### pip and uv

For pip, set the address of the index in the sandbox, for example in a
script of the project. `PYPI_TOKEN` is the variable of your custom secret:

```console
$ export PIP_INDEX_URL="https://user:${PYPI_TOKEN}@pypi.example.com/simple"
$ pip install my-package
```

For uv, name the index in `pyproject.toml`:

```toml
[[tool.uv.index]]
name = "company"
url = "https://pypi.example.com/simple"
```

Then make the custom secret with `--env UV_INDEX_COMPANY_PASSWORD`, and start
the sandbox with `--env UV_INDEX_COMPANY_USERNAME=user`.

### Go

For modules in private GitHub repositories, set the `github` secret, and tell
Go to get them directly:

```console
$ sandpit secret set github
$ sandpit run claude --env 'GOPRIVATE=github.com/my-org/*'
```

For a private module proxy, use a custom secret, and set this in the sandbox:

```console
$ export GOPROXY="https://user:${GO_PROXY_TOKEN}@goproxy.example.com,direct"
$ export GONOSUMDB="example.com/*"
```

### Packages in a template build

A build is not in your sandbox, and it does not get your custom secrets. Use
`--secret` of `sandpit template build`. See
[Give a secret to a build](../templates.md#give-a-secret-to-a-build).

## The proxy and the CA of your company

The daemon runs as a service, so it does not get the proxy variables of your
shell. `sandpit setup` finds them and offers to write them to the settings. To
do this yourself:

1. Set the proxy, and the hosts that need no proxy:

   ```console
   $ sandpit settings set network.upstream_proxy http://proxy.example.com:3128
   $ sandpit settings set network.no_proxy example.com 10.0.0.0/8
   ```

   When the URL has a password, use
   `sandpit settings set network.upstream_proxy --value-stdin`.

2. When the proxy or a registry has a certificate of your own CA, give the CA
   file:

   ```console
   $ sandpit settings set network.upstream_ca_file /etc/ssl/corp-ca.pem
   ```

3. Restart the daemon, and then the sandboxes. The sandboxes get the CA at
   their start:

   ```console
   $ sandpit daemon restart
   $ sandpit restart claude-my-app
   ```

When your company blocks Docker Hub and has a copy of it, use
`mirror.upstreams`. See [Templates](../templates.md#registry-mirror).

## Check the result

```console
$ sandpit policy check https://npm.example.com --sandbox claude-my-app
ALLOW npm.example.com:443
...
Intercept: yes (the proxy decrypts TLS for this host)
$ sandpit exec claude-my-app -- npm view @my-org/my-package version
1.0.0
```

`Intercept: yes` tells that the gateway can write the token.

## When it does not work

| What you see | What to do |
| --- | --- |
| HTTP 401, and `Intercept: no` | The host of the request is not the host of the secret. Compare the names. |
| HTTP 401, and `Intercept: yes` | The sandbox started before the secret, or the token is not valid. Restart the sandbox, then set the token again with `sandpit secret set npm-registry`. |
| HTTP 403 from Sandpit | Run `sandpit policy log --decision deny`. The rule `builtin:private-address` needs step 2 of [Private packages](#private-packages). |
| `certificate signed by unknown authority`, or HTTP 502 from Sandpit | Set `network.upstream_ca_file`, and restart the daemon. |
| `builtin:credential-place` in the log | The tool sends the token in the query or in the body. See [Places of a custom secret](../credentials.md#places-of-a-custom-secret). |

This guide was tested with small local servers: an image registry with a
password, an npm registry, a Python index and a company CA. The Go and uv
examples come from the documentation of these tools.

## More information

- [Credentials](../credentials.md): all kinds of secrets.
- [Settings](../configuration.md#keys): the keys of the proxy and of the
  mirror.
- [Network rules](network-rules.md): allow only what a sandbox needs.
