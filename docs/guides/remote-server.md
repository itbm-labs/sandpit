# Run sandboxes on a remote server

This guide shows how to run the sandboxes on a Linux server, and to control
them from your computer over SSH. The agents continue to work when you close
your laptop.

## Before you start

- You can log in to the server with `ssh` and a key. The server asks for no
  password.
- The server has the requirements of [Sandpit on Linux](../install.md#requirements).
  A cloud server with no KVM works with the gVisor backend.
- Sandpit is installed on both computers.

## Prepare the server

1. Log in to the server, and set up Sandpit. `--linger` keeps the daemon after
   you log out:

   ```console
   $ ssh me@build.example.com
   $ sandpit setup --linger
   $ sandpit doctor
   ```

2. Make a folder for your projects. This guide uses `/srv/work`:

   ```console
   $ sudo install -d -o "$(id -un)" /srv/work
   ```

3. Go back to your computer. Make sure that SSH finds the program with no
   interactive shell:

   ```console
   $ ssh me@build.example.com command -v sandpit
   /usr/bin/sandpit
   ```

   With no output, put a link to `sandpit` in `/usr/local/bin` of the server.

## Connect

A token decides what a client can do. A `run` token can make and use
sandboxes, but it can use only the folders that you name.

1. Make a token on the server for the folder `/srv/work`, and save the host on
   your computer:

   ```console
   $ ssh me@build.example.com sandpit token create laptop --scope run --root /srv/work -q | sandpit host add build ssh://me@build.example.com --token-stdin
   Saved host build: ssh://me@build.example.com (access run over ssh, version 0.1.0).
   The token laptop on the server is in the keychain.
   Use it with: sandpit --host build ls. To make it the default, run: sandpit host use build
   ```

2. Check the connection:

   ```console
   $ sandpit --host build doctor
   ok    daemon     version 0.1.0 at ssh://me@build.example.com
   ok    transport  SSH to the remote socket of the daemon
   info  scope      the run scope (token laptop)
   ```

To change the policy, the secrets or the settings from your computer, use a
token with `--scope admin`. For a server that you share, keep `run`.

## Work with a sandbox

Paths are folders of the server. The sandbox does not see the files of your
computer.

1. Get the project onto the server, for example with Git:

   ```console
   $ ssh me@build.example.com git clone https://github.com/my-org/my-app.git /srv/work/my-app
   ```

2. Set the key of the agent. This needs an `admin` token, or a login on the
   server:

   ```console
   $ ssh -t me@build.example.com sandpit secret set anthropic
   ```

3. Start the agent:

   ```console
   $ sandpit --host build run claude /srv/work/my-app
   ```

4. Press Ctrl-P Ctrl-Q to detach. The agent continues on the server. To go
   back, use the same command, also from another computer.

When the SSH connection stops, the agent continues too.

## Open a port

A published port opens on the server, on its own loopback address. To open a
port of the sandbox on your computer, forward it:

```console
$ sandpit --host build port forward claude-my-app 3000
127.0.0.1:3000 -> 3000/tcp
Forwarding to sandbox claude-my-app. Press Ctrl-C to stop.
```

You can also publish the port, and use an SSH tunnel:

```console
$ sandpit --host build port publish claude-my-app 3000
$ ssh -N -L 3000:127.0.0.1:3000 me@build.example.com
```

Do not publish a port on `0.0.0.0` of a server only to reach it from your
computer. Each person in the network can then open it.

## Move a sandbox

`sandpit move` moves a sandbox with its disk to another computer. It needs an
`admin` token. Save the server a second time, with another name:

```console
$ sandpit host add build-admin ssh://me@build.example.com --scope admin
$ sandpit move claude-my-app build-admin
```

- In direct and review mode, the workspace folder must exist on the server at
  the same path. Copy it first, or give `--workspace`.
- Secrets do not move. Set them on the server.

See [Move a sandbox to another host](../remote.md#move-a-sandbox-to-another-host).

## With no SSH

When a client cannot use SSH, the daemon can listen on a TLS port. Each client
then needs a certificate and a token. Open the port only for the addresses of
your clients. See [Connect over TLS](../remote.md#connect-over-tls).

A client can also connect through a tunnel or a reverse proxy, for example
Cloudflare Tunnel. Then the server needs no open port. See
[Connect over HTTP](../remote.md#connect-over-http).

## Check the result

```console
$ sandpit host ls
NAME    URL                          AUTH    SCOPE   TOKEN    CURRENT
build   ssh://me@build.example.com   token   run     laptop   -
$ sandpit --host build ls
```

To make the server the default, run `sandpit host use build`. To go back, run
`sandpit host use local`.

## When it does not work

| What you see | What to do |
| --- | --- |
| `Host key verification failed` | Connect one time with `ssh`, and check the host key. |
| `Permission denied` | `sandpit` cannot answer a password question. Add your key with `ssh-add`. |
| `the workspace is a host folder, and the token has no roots` | Make the token again with `--root FOLDER`. |
| The sandboxes stop when you log out | Turn on lingering. See [The sandboxes stop when I log out](../troubleshooting.md#the-sandboxes-stop-when-i-log-out). |
| HTTP 401 or 403 | The token has expired, or its scope is too small. See [the troubleshooting page](../troubleshooting.md#the-daemon-refuses-a-request-with-401-or-403). |

## When you lose a computer

Remove the access of a computer that you lost. On the server, remove its SSH
key from `~/.ssh/authorized_keys`. Then find its tokens, and remove each one:

```console
$ sandpit token ls
$ sandpit token rm laptop
```

A token stops at once.

## More information

- [Remote daemons](../remote.md): all details, tokens and limits.
- [Editors](editors.md): open a sandbox of the server in your editor.
