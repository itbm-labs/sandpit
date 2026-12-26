# Published ports

This page explains how to make a TCP server in a sandbox available on the
host: how to publish, list and remove ports, the free host ports, the ports
that programs listen on, the host addresses, what occurs when the sandbox
stops and starts, the limits, the security rules and how to correct
problems. It also explains how to
[forward a port to your computer](#forward-a-port-to-your-computer), for
example when the daemon is on a server.

## How a published port works

A published port connects a port on the host to a port in the sandbox. For
example, `sandpit port publish claude-my-app 8080:3000` opens
`127.0.0.1:8080` on the host and forwards it to port 3000 in the sandbox.

For each connection, these steps occur:

1. A program on the host, for example your browser, connects to the host
   port.
2. The daemon accepts the connection. It opens a stream to the guest agent
   of the sandbox, on the guest channel that `sandpit exec` also uses. The
   connection does not go through the network gateway of the sandbox.
3. The guest agent connects to the guest port on `127.0.0.1`. If nothing
   listens there, it tries `[::1]`.
4. The daemon and the guest agent copy the data in the two directions.

The server in the sandbox must listen on a loopback address (`127.0.0.1`
or `::1`) or on all addresses (`0.0.0.0` or `::`). A server that listens
only on the address of the network card of the sandbox gets no
connections.

The server in the sandbox sees each connection come from the loopback
address of the guest. It does not see the address of the host program.

## Publish a port

1. Start the server in the sandbox. For example, start a development
   server on port 3000:

   ```console
   $ sandpit exec -d claude-my-app -- npm run dev -- --port 3000
   ```

2. Publish the guest port on a host port:

   ```console
   $ sandpit port publish claude-my-app 8080:3000
   127.0.0.1:8080 -> 3000/tcp
   ```

3. On the host, open `http://127.0.0.1:8080`.

To publish a port when you make the sandbox, give `-p` to `sandpit run` or
`sandpit create`. The spec is the same:

```console
$ sandpit run claude -p 8080:3000
```

The daemon reserves the host ports before it pulls the template. When
another program or another sandbox uses a host port, the command fails, and
the daemon makes no sandbox. For a sandbox that exists, `run` publishes the
ports of `-p` that the sandbox does not have. In a `sandpit.yaml` file, use
the key [`ports`](environment-files.md#ports).

You can publish a port before the server starts. Until the server listens,
the daemon accepts each connection and then resets it.

You can give more than one port in one command:

```console
$ sandpit port publish claude-my-app 5173:5173 6006:6006
```

The CLI checks all specs before it sends the first request. If one spec is
not correct, the command publishes no port.

### Port specs

A port spec has the form `[[HOST_IP:]HOST_PORT:]GUEST_PORT[/tcp]`. The spec
is the same for `sandpit port publish`, for `-p` of `sandpit run` and
`sandpit create`, and for `ports` in a `sandpit.yaml` file.

| Spec | Host address | Guest port |
| --- | --- | --- |
| `3000` or `0:3000` | A [free host port](#free-host-ports) on `127.0.0.1` | 3000 |
| `8080:3000` | `127.0.0.1:8080` | 3000 |
| `localhost:8080:3000` | `127.0.0.1:8080` | 3000 |
| `8000-8002:3000-3002` | `127.0.0.1:8000`, `:8001` and `:8002` | 3000, 3001 and 3002 |
| `127.0.0.1:8080:3000/tcp` | `127.0.0.1:8080` | 3000 |
| `[::1]:8080:3000` | `[::1]:8080` (IPv6 loopback) | 3000 |
| `0.0.0.0:8080:3000` | Port 8080 on all IPv4 addresses of the host | 3000 |
| `[::]:8080:3000` | Port 8080 on all IPv6 and IPv4 addresses of the host | 3000 |
| `192.168.1.20:8080:3000` | Port 8080 on one address of the host | 3000 |
| `0.0.0.0:0:3000` | A free host port on all IPv4 addresses of the host | 3000 |

- The default host address is `127.0.0.1`.
- Put an IPv6 address in brackets. Do not put an IPv4 address in
  brackets.
- The host address is an IP address or `localhost`. `localhost` is always
  `127.0.0.1`. Another host name is not correct. For IPv6, use `[::1]`.
- The ports are from 1 to 65535. Host port 0 is a free host port.
- `HOST_PORT` and `GUEST_PORT` can be ranges with the same number of ports.
  A range has at most 32 ports. For a guest range with no host port, each
  port gets a free host port.
- Sandpit publishes TCP ports only. `/udp` is not correct.
- An IPv6 zone (for example `%eth0`), a multicast address and an IPv6
  link-local address are not correct.
- An IPv4-mapped IPv6 address, for example `[::ffff:127.0.0.1]`, becomes
  the IPv4 address.
- A sandbox cannot have a host address of the daemon: the address of
  `remote.http.listen` or `remote.tls.listen`.

A spec that is not correct stops the command with exit code 125, before
the first request to the daemon.

### Free host ports

With no host port, or with host port 0, the daemon selects a free host port:

1. It uses the number of the guest port, when no program and no sandbox uses
   that host port. The daemon does not do this for a guest port below 1024.
2. Else it uses a free port that the system gives.

The command shows the host port:

```console
$ sandpit port publish claude-my-app 3000
127.0.0.1:3000 -> 3000/tcp
```

The daemon keeps the host port with the sandbox. So the port stays the same
when the sandbox or the daemon starts again. If another program uses the
port at a later start, the port gets the state `failed`. Then remove the
port, and publish the guest port again.

When you publish the same guest port on the same host address again, the
daemon gives you the host port that the guest port has already.

## List the published ports

1. Show the ports of one sandbox:

   ```console
   $ sandpit port ls claude-my-app
   HOST            GUEST     STATE      CONNECTIONS  ERROR
   127.0.0.1:8080  3000/tcp  listening  1
   ```

2. Show the ports of all sandboxes, the stopped sandboxes included:

   ```console
   $ sandpit port ls
   ```

   The output then has a `SANDBOX` column first.

The command also shows the ports that programs in the sandbox listen on and
that are not published. See
[Ports that programs listen on](#ports-that-programs-listen-on).

`--format json` shows the published ports as a JSON list. `-q` shows only
their host addresses. `sandpit inspect NAME` shows one `Port:` row for each port, for
example `Port:  127.0.0.1:8080 -> 3000/tcp (listening)`.

### Port states

| State | Meaning |
| --- | --- |
| `listening` | The host port is open. The daemon forwards its connections to the guest. |
| `stopped` | The sandbox does not run, so the host port is closed. The port opens at the next start. |
| `failed` | The daemon cannot open the host port, or the guest agent cannot forward ports. The `ERROR` column tells why and what to do. |

`CONNECTIONS` is the number of open connections through the port.

## Ports that programs listen on

When an agent starts a web server in the sandbox, you do not have to know
its port. The guest agent reports the TCP ports that programs in the
sandbox listen on. Sandpit shows you the ports that are not published:

- **At the end of `sandpit run` and `sandpit attach`.** When the agent
  exits, or when you detach, the CLI shows the ports one time, with the
  command that publishes them:

  ```text
  Port 5173 (node) listens in sandbox claude-my-app and is not published.
  Publish it with: sandpit port publish claude-my-app 5173
  ```

- **In `sandpit port ls`.** A port that is not published has no host
  address, and its state is `listening, not published`. The `PROGRAM`
  column has the name of the program:

  ```console
  $ sandpit port ls claude-my-app
  HOST            GUEST     STATE                     PROGRAM  CONNECTIONS  ERROR
  127.0.0.1:8080  3000/tcp  listening                 node     1            -
  -               5173/tcp  listening, not published  node     -            -
  ```

- **In `sandpit inspect NAME`**, and in the
  [local API](api.md#published-ports), in the field `listening_ports` and in
  the event `port.listen`.

A container port that Docker in the sandbox publishes (`docker run -p`) is
also in the list. Its program is `docker-proxy` or `dockerd`.

These rules apply:

- The list has the ports that a published port can reach: the ports on a
  loopback address of the guest and on all addresses.
- The list has at most 64 ports for each sandbox.
- The guest agent looks for new ports each 2 seconds while something
  occurs in the sandbox. In a quiet sandbox, it looks each 10 seconds, until
  a program writes output or a command starts.
- The CLI does not show the ports that the coding agent itself listens on,
  for example for its login.
- The program name comes from the sandbox. A program can select its own
  name, so do not trust it.
- A sandbox that started before a Sandpit update can have an old guest agent
  that does not report its ports. Stop the sandbox and start it again.

### Publish the ports automatically

The setting `ports.auto_publish` in `settings.yaml` tells what Sandpit does
with a port that is not published:

| Value | What Sandpit does |
| --- | --- |
| `off` (the default) | It only shows the port. |
| `ask` | At the end of `sandpit run` and `sandpit attach`, the CLI asks if you want to publish the ports. It asks only in a terminal. |
| `on` | The daemon publishes the port at once on `127.0.0.1`, with the same number. |

```yaml
ports:
  auto_publish: "on"
```

With `on`, these rules apply:

- The daemon publishes a port only when it is 1024 or higher, and when the
  same host port is free. Else the port stays `listening, not published`. Then publish it with a
  [free host port](#free-host-ports).
- The state of the port is `listening, auto-published`. The daemon removes
  the port when the program or the sandbox stops, and publishes it again
  when the program listens again.
- To keep the port, publish it yourself: `sandpit port publish NAME 5173`.
- To close the port, remove it with `sandpit port rm`. The daemon does not
  publish it again until the sandbox starts again.
- The daemon publishes at most 16 ports of each sandbox itself. It never
  publishes the ports of the coding agent itself.
- With a remote daemon, the ports open on the server.

CAUTION: With `on`, the programs in the sandbox select which free ports of
`127.0.0.1` they get. For example, a program in the sandbox can listen on
port 5432. A program on the host that looks for a PostgreSQL server on
`127.0.0.1:5432` then connects to the sandbox, and can send it a password.
Use `on` only when you trust the programs in your sandboxes, or when no
program on the host connects to local servers by itself.

## Remove a published port

1. Remove the port on all host addresses:

   ```console
   $ sandpit port rm claude-my-app 8080
   127.0.0.1:8080 -> 3000/tcp
   ```

2. Or remove the port on one host address only:

   ```console
   $ sandpit port rm claude-my-app [::1]:8080
   ```

The daemon closes the host port and resets its open connections. A spec of
`port rm` has the form `[HOST_IP:]HOST_PORT[:GUEST_PORT]`. With a guest
port, the command removes the port only when it forwards to that guest port.
So the spec of the publish also removes the port:

```console
$ sandpit port rm claude-my-app 8080:3000
```

If the sandbox has no such port, the command fails with exit code 125. The
Tab key completes the published ports of the sandbox.

## Forward a port to your computer

`sandpit port forward` opens a port on the computer where you run the
command. It forwards each connection to a port of the sandbox, until you
stop the command. Use it for these tasks:

- Open a port of a sandbox when the daemon is on
  [a remote host](remote.md). A published port opens on the server, but a
  forwarded port opens on your computer.
- Look at a server in a sandbox for a short time, with no published port.

| | `port publish` | `port forward` |
| --- | --- | --- |
| Where the port opens | On the host of the daemon | On the computer of the command |
| How long | Until you remove it | Until the command ends |
| Addresses | Each address of the host | Loopback addresses only |

To forward a port:

1. Start the server in the sandbox.
2. Forward the port. With only one number, the port is the same on both
   sides:

   ```console
   $ sandpit --host build port forward claude-my-app 3000
   127.0.0.1:3000 -> 3000/tcp
   Forwarding to sandbox claude-my-app. Press Ctrl-C to stop.
   ```

3. On your computer, open `http://127.0.0.1:3000`.
4. Press Ctrl-C to stop. The command closes the port and its connections.

A spec has the form `[[LOCAL_IP:]LOCAL_PORT:]PORT`. `LOCAL_PORT` and `PORT`
can be ranges with the same number of ports. You can give more than one
spec:

```console
$ sandpit port forward claude-my-app 8080:3000 5432
```

- `LOCAL_IP` must be a loopback address, for example `127.0.0.1` or
  `[::1]`. The default is `127.0.0.1`.
- You can start the command before the server. Until the server listens,
  the command closes each connection and tells you why.
- The connections use the connection to the daemon: the local socket, SSH,
  TLS or HTTPS. No other port opens on the server.
- With an `ssh://` host, each open connection is one `ssh` process. The
  login must not ask for a password.
- A token needs the scope `run`.
- When the sandbox stops, its connections end. The command continues, and
  the port works again after the next start.
- `--format json` writes one line with the list of the ports when they are
  open.

## Ports, stop, start and restart

The daemon keeps the published ports with the sandbox. You do not publish
them again after a stop.

- **Publish while the sandbox is stopped.** The daemon keeps the port with
  the state `stopped`. It opens the host port at the next start.
- **Stop.** The daemon closes the host ports and resets their open
  connections. A program that connects then gets "connection refused".
- **Start.** The daemon opens the host ports again. If it cannot open a
  host port, for example because another program uses it, the port gets
  the state `failed`. The start does not fail. `sandpit start`,
  `sandpit run` and `sandpit attach` show a warning for each failed port.
- **Daemon restart.** The sandboxes keep running. The new daemon opens the
  host ports of the running sandboxes again. The open connections end, and
  for a short time the host ports are closed. If another program takes a
  port in this time, the port gets the state `failed`.
- **Remove.** `sandpit rm` closes the host ports and makes the host
  addresses free for other sandboxes.

To try a failed port again, publish the same spec again:

```console
$ sandpit port publish claude-my-app 8080:3000
```

The same publish again is not an error. It keeps the port and its creation
time, and it tries to open a failed host port again.

A sandbox that started before a Sandpit update can have an old guest agent
with no port forwarding. Its ports get the state `failed` with the hint
"Restart the sandbox to use port forwarding." Stop the sandbox and start
it again.

## Host addresses

| Host address | Who can connect |
| --- | --- |
| `127.0.0.1` (the default) or `::1` | Programs on this host only, the programs of other users included. |
| An address of a network card of the host | Other computers that can reach this address. |
| `0.0.0.0` | Other computers, on all IPv4 addresses of the host. |
| `::` | Other computers, on all IPv6 and IPv4 addresses of the host. |

For an address that is not a loopback address, `port publish` shows a
warning: other computers can connect to the port.

On a host with no IPv6, a port on `::` listens on all IPv4 addresses. A
port on `::1` then cannot open. A publish while the sandbox runs fails,
and at a start the port gets the state `failed`.

A host address and port belongs to one sandbox only. This also applies
when the sandbox is stopped, and when the port has the state `failed`.

- `0.0.0.0` overlaps each IPv4 address with the same port.
- `::` overlaps each IPv6 address and each IPv4 address with the same
  port.
- `0.0.0.0` and `::1` do not overlap.

A publish that overlaps a port of another sandbox fails. The error names
the other sandbox, and the hint gives the command that removes its port.
In one sandbox, two ports that overlap are also not correct. For example,
one host address cannot forward to two guest ports.

## Limits

| Limit | Value |
| --- | --- |
| Published ports in each sandbox | 32 |
| Open connections in each sandbox, for all its published ports | 256 |
| Open connections in each sandbox, for all `port forward` commands and SDK clients | 128 |
| Open connections of one `port forward` command with an `ssh://` host | 32 |
| Time to open the stream to the guest agent | 30 seconds |
| Time for the guest agent to connect to the guest port | 5 seconds |
| Idle time of a connection | No limit |

- A connection over the limit of 256 gets a TCP reset at once. The daemon
  writes a warning to its log, at most one time in 10 seconds.
- There is no idle time limit, because the connections of a development
  server, for example a WebSocket, can stay open for a long time with no
  data. The daemon uses TCP keepalive on the host connections, and the
  guest agent uses it on the guest connections.
- Each side can close its sending side first and still receive data
  (half-close). This has no time limit.
- A daemon that does not run as root cannot listen on a host port below
  1024, unless the host lets it. See
  [A port below 1024 needs privileges](#a-port-below-1024-needs-privileges).

Sandpit does not publish UDP ports.

## Security

A published port lets programs on the host, or on other computers, send
data to a server in the sandbox. Publish only the ports that you need, and
remove them when you do not need them.

- **Loopback by default.** A port on `127.0.0.1` accepts connections only
  from this host. Other users of the host can also connect. On a shared
  host, make the server in the sandbox ask for a password or a token.
- **Other addresses.** On `0.0.0.0`, `::` or the address of a network
  card, other computers can connect. Use a firewall to control them.
- **Browsers.** A page from a published port has the origin of the host
  address, for example `http://127.0.0.1:8080`. Browsers do not keep
  cookies apart by port. The browser then sends the cookies of your other
  local services on the same host name to the server in the sandbox. Use
  a separate browser profile for published ports when you use other local
  services with a login.
- **No route between sandboxes.** A guest cannot connect to the host
  address of a published port through the gateway. This applies to
  `host.sandpit.internal`, to IP and CIDR rules, to host names that
  resolve to the address, and to the upstream proxy. No allow rule can
  open it. See [the published-port rule](network-policy.md#published-ports-of-other-sandboxes).
- **Forwarded ports.** `port forward` listens only on a loopback address of
  your computer. The other users of your computer can connect while the
  command runs, and the rule for browsers above applies too. The gateway
  does not know a forwarded port. If you forward a port on the computer of
  the daemon, a sandbox with an allow rule for that port of
  `host.sandpit.internal` can connect to it. With no such rule, no sandbox
  can connect.
- **The guest selects nothing on the host.** Only the API and the CLI
  publish ports, unless you set `ports.auto_publish` to `on`. See
  [Publish the ports automatically](#publish-the-ports-automatically). The
  guest agent connects only to `127.0.0.1` and `[::1]` in the guest, never
  to an address that the guest gives.
- **No connection data in logs.** The daemon does not read or keep the
  data of a connection. No log line, event or error contains it.

## Events and the API

The daemon sends a `port.state` event for each change of the state of a
port. The data has `sandbox`, `host_ip`, `host_port`, `guest_port`,
`protocol`, `state` and `error`. The state is `listening`, `stopped`,
`failed` or `removed`.

```console
$ curl -N --unix-socket "$SOCK" 'http://sandpitd/v1/events?types=port.state'
```

A `port.listen` event tells that a program in a sandbox started or stopped
to listen on a port. The data has `sandbox`, `guest_port`, `state` (`open` or
`closed`), `process` and `agent`.

The API has `GET`, `POST` and `DELETE /v1/sandboxes/{id}/ports`:

```console
$ curl --unix-socket "$SOCK" -X POST -H 'Content-Type: application/json' \
    -d '{"host_port": 8080, "guest_port": 3000}' \
    http://sandpitd/v1/sandboxes/claude-my-app/ports
$ curl --unix-socket "$SOCK" -X DELETE \
    'http://sandpitd/v1/sandboxes/claude-my-app/ports?host_port=8080'
```

With `"host_port": 0`, the daemon selects a free host port, and the answer
has it. `POST /v1/sandboxes` also has the field `ports`, with the same
objects.

See [Local API](api.md) for the socket and the error format.

A program can also connect to a port of a sandbox with no published port:
`DialPort` in the Go SDK, `dialPort` in TypeScript and `dial_port` in
Python. See
[Connections to a port of a sandbox](api.md#connections-to-a-port-of-a-sandbox).

At the debug log level (`sandpitd -log-level debug`), the daemon writes one
`port connection` line for each connection. The line has the host address,
the guest port, the number of bytes in each direction, the duration and
the reason of the end.

## Problems and fixes

### The host address is in use by another program

The error is "the host address 127.0.0.1:8080 is in use by another
program".

1. Find the program that uses the port:

   ```console
   $ ss -ltnp 'sport = :8080'
   ```

2. Stop that program, or publish another host port. To let the daemon
   select a free host port, give only the guest port, for example `3000`.
3. If the port has the state `failed`, publish the same spec again.

### The daemon uses the host address

The error is "the Sandpit daemon uses the host address 127.0.0.1:7780".
The setting `remote.http.listen` or `remote.tls.listen` has this address. A
sandbox cannot publish a port there, also when the listener does not run.
Else a program in the sandbox could get the API tokens of the clients.

1. Publish another host port, for example `8080:7780`.
2. Or set the listener to another address, and restart the daemon.

When you set a listener to an address that a sandbox publishes, the sandbox
no longer publishes that port after the daemon starts again. The daemon log
has a warning.

### A port below 1024 needs privileges

The error is "the daemon cannot listen on 127.0.0.1:80: a port below 1024
needs privileges".

1. Use a host port from 1024 to 65535, for example `8080:80`.
2. Or, on Linux, let users listen on lower ports:

   ```console
   $ sudo sysctl net.ipv4.ip_unprivileged_port_start=80
   ```

### The connection is reset at once

The daemon resets a connection when the guest agent cannot connect to the
guest port.

1. Make sure that the server in the sandbox runs.
2. Make sure that the server listens on `127.0.0.1`, `::1`, `0.0.0.0` or
   `::`, on the guest port:

   ```console
   $ sandpit exec claude-my-app -- ss -ltn
   ```

   If the template has no `ss`, use `netstat -ltn`.

3. If the server listens on another address, change its settings. Many
   development servers have a `--host` option.
4. Make sure that the sandbox has fewer than 256 open connections.

### No server listens on port N in sandbox NAME

`port forward` shows this text when the guest agent cannot connect to the
port. Do the steps of
[The connection is reset at once](#the-connection-is-reset-at-once).

### The port has the state failed

Read the `ERROR` column of `sandpit port ls NAME`. It tells the cause and
what to do.

| The error contains | What to do |
| --- | --- |
| "Restart the sandbox to use port forwarding." | Stop the sandbox and start it again. |
| "is in use by another program" | See [The host address is in use by another program](#the-host-address-is-in-use-by-another-program). |
| "a port below 1024 needs privileges" | See [A port below 1024 needs privileges](#a-port-below-1024-needs-privileges). |
| "the host has no address" | Remove the port, and publish it on an address of this host. |
| "the host does not support IPv6" | Remove the port, and publish it on an IPv4 address, for example `127.0.0.1`. |

### Another sandbox publishes the address

The error is "the host address 127.0.0.1:8080 is published by sandbox
NAME". Remove the port of the other sandbox first, or use another host
port:

```console
$ sandpit port rm NAME 8080
```

### A sandbox cannot connect to a published port

A connection from a sandbox to `host.sandpit.internal:8080`, where 8080 is
a published port, is blocked with the rule ID `builtin:published-port`.
This is correct: there is no route between sandboxes. In the sandbox that
publishes the port, connect to the guest port on `127.0.0.1`.
