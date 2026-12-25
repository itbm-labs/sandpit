# Event sinks

This page explains event sinks. An event sink is a place outside the
daemon that gets a copy of the daemon events, for example a file, a syslog
server or a SIEM. The page tells how to add a sink, what the records hold,
how to give a sink a credential, how an organisation adds sinks, and how
to find problems.

## What an event sink is

The daemon makes events, for example network decisions, approvals, alerts
and changes of the state of a sandbox. `sandpit system events` and
`GET /v1/events` show these events as they occur. An event sink sends a
copy of them to another place, also when no client is connected.

- The setting `event_sinks` gives your sinks, at most 16. An organisation
  policy can add more sinks.
- Each sink has a type: `jsonl`, `syslog`, `otlp` or `http`.
- Each sink has its own queue and its own worker. A slow or failing sink
  does not stop the daemon, the sandboxes or another sink.
- The daemon sends the records itself. The records do not go through the
  network gateway of the sandboxes, so the network policy does not apply
  to them.
- A record never holds a secret value, a token, a code, a header value or
  a full URL. The daemon copies only the data fields that it knows are
  safe.

## Add a sink

1. Add the sink to `~/.config/sandpit/settings.yaml`. This example writes
   all events to a file:

   ```yaml
   event_sinks:
     - name: audit-file
       type: jsonl
       path: /var/log/sandpit/events.jsonl
   ```

2. Tell the daemon to read the settings again:

   ```sh
   sandpit daemon reload
   ```

   When the entry of the sink has an error, the command shows it.

3. Make sure that the sink works:

   ```sh
   sandpit system sinks ls
   ```

   The state of the sink is `ok`. After the next event, `DELIVERED` is
   more than 0.

[Configuration](configuration.md) gives each key of `event_sinks`. A
reload keeps each sink that did not change. A sink that changed starts
again, and keeps the events in its queue. A removed sink stops at once,
and the events in its queue are lost.

## Types of sinks

### JSON lines file (jsonl)

A `jsonl` sink writes one record on each line of a file.

```yaml
event_sinks:
  - name: audit-file
    type: jsonl
    path: /var/log/sandpit/events.jsonl
    types: [network.decision, approval.resolved, alert]
```

- The daemon makes the file with mode `0600`, and its folder with mode
  `0700`, when they do not exist. The daemon user must be able to write
  to the folder.
- At 64 MiB, the daemon moves the file to `events.jsonl.1` and starts a
  new file. An older `events.jsonl.1` is replaced.
- You can also use logrotate. When another program moves or removes the
  file, the daemon makes a new file at the next batch.

### Syslog (syslog)

A `syslog` sink sends each record as one RFC 5424 message:

```text
<PRI>1 TIMESTAMP HOSTNAME sandpitd PROCID MSGID - MSG
```

The facility is `local0`. The severity comes from the event. `MSGID` is
the event type. `MSG` is the JSON record.

```yaml
event_sinks:
  - name: local-syslog
    type: syslog
  - name: central-syslog
    type: syslog
    network: tls
    address: syslog.example.com:6514
    tls_ca_file: /etc/sandpit/syslog-ca.pem
    types: [alert]
```

| `network` | Transport |
| --- | --- |
| `unix` (the default) | A local socket. With no `address`, the sink uses `/dev/log`, `/var/run/syslog` or `/var/run/log`. |
| `udp` | One message in each datagram. |
| `tcp` | Octet counting (RFC 6587): the length of the message, a space and the message. |
| `tls` | Octet counting over TLS 1.2 or later (RFC 5425). The sink always checks the certificate of the server. |

### OpenTelemetry logs (otlp)

An `otlp` sink sends the records as OpenTelemetry logs to a collector,
for example the OpenTelemetry Collector.

```yaml
event_sinks:
  - name: otel
    type: otlp
    endpoint: https://otel.example.com:4318
  - name: otel-grpc
    type: otlp
    protocol: grpc
    endpoint: https://otel.example.com:4317
```

| `protocol` | Request |
| --- | --- |
| `http/protobuf` (the default) | An HTTP POST with a protobuf body. An endpoint with no path gets the path `/v1/logs`. |
| `http/json` | An HTTP POST with the JSON form of OTLP. An endpoint with no path gets the path `/v1/logs`. |
| `grpc` | The `Export` call of the service `LogsService`. The endpoint has no path. |

Each record is one log record:

- The body is the JSON record, as a string.
- The time is the time of the event.
- The attributes are `sandpit.event.type`, `sandpit.event.seq`,
  `sandpit.format` and, for an event of a sandbox, `sandpit.sandbox`.
- The resource has `service.name` (`sandpitd`), `service.version` and
  `host.name`.

When the collector tells that it did not keep some records, the daemon
logs the number. It does not send these records again.

### HTTP (http)

An `http` sink sends the records in HTTP POST requests. The body is JSON
lines: each record and a line break. The content type is
`application/x-ndjson`.

```yaml
event_sinks:
  - name: siem
    type: http
    endpoint: https://siem.example.com/ingest/sandpit
    format: ocsf
```

### Rules for otlp and http

- The endpoint starts with `https://`. It starts with `http://` only for
  a loopback address, such as `127.0.0.1` or `localhost`.
- The daemon always checks the certificate of the server. It trusts the
  system certificates and the certificates in `tls_ca_file`.
- The daemon does not follow redirects. So the credential headers never
  go to another host.
- The daemon uses the proxy of its environment (`HTTPS_PROXY` and
  `NO_PROXY`). It never uses a proxy for a loopback address. The setting
  `network.upstream_proxy` does not apply to sinks.
- A request has at most 4 MiB. The daemon sends a larger batch in more
  requests.
- A status from 200 to 299 is a success. With status 413, the daemon
  sends the records again in two smaller requests. When the collector
  refuses one record as too large, the daemon drops that record and logs
  this. Each other status is a failure, and the daemon sends the batch
  again later.
- The daemon reads only the status code of the answer. No text of the
  answer goes into the daemon log or the state of the sink.

Do not put a token in the endpoint. Give the sink a credential. See
[Credentials of a sink](#credentials-of-a-sink).

## The records

The `format` key sets the format of the records.

| `format` | Record |
| --- | --- |
| `sandpit` (the default) | The event as `GET /v1/events` gives it: `seq`, `time`, `type`, `sandbox` (for an event of a sandbox) and `data`. |
| `ocsf` | An [OCSF](https://schema.ocsf.io/1.10.0/) 1.10.0 record, for a SIEM. See [OCSF export](network-policy.md#ocsf-export). |

An example record in the `sandpit` format:

```json
{"seq":412,"time":"2026-12-01T10:15:02.183Z","type":"network.decision","sandbox":"claude-my-app","data":{"time":"2026-12-01T10:15:02.181Z","sandbox":"claude-my-app","host":"example.com","port":443,"path_type":"forward","decision":"deny","rule_id":"preset:default-deny","kind":"network","bytes_sent":0,"bytes_received":0,"duration_ms":0}}
```

- Each record is one JSON object with no line break.
- A record has at most 64 KiB. A larger record is replaced by a short
  record with `seq`, `time`, `type`, `sandbox`, `"truncated": true` and
  `size`.
- The `data` of a record holds only the fields that the daemon knows are
  safe. For example, a browser approval keeps the host and the path of
  the URL, but not the query. The process of an approval keeps only the
  program, not its arguments.

### Event types

The `types` key selects the event types that a sink gets. With no
`types`, the sink gets all of these types:

| Type | What occurred |
| --- | --- |
| `sandbox.state` | A sandbox changed its state. |
| `network.decision` | The gateway allowed or denied a connection. |
| `approval.requested`, `approval.resolved` | An approval was asked for, or answered. |
| `alert` | The daemon found a problem, for example a credential that went to the wrong host. |
| `operation` | A long operation, such as a create, started or ended. |
| `port.state` | A published port changed its state. |
| `port.listen` | A program in a sandbox started or stopped to listen on a TCP port. |
| `ssh.signature` | A sandbox asked the SSH agent for a signature. |
| `ssh.session` | An SSH session to a sandbox opened or closed. |
| `display.connected`, `display.disconnected` | A viewer connected to the display of a sandbox, or disconnected. |
| `review` | You applied or discarded the changes of a sandbox in review mode. |
| `oauth.browser` | The browser shim of a sandbox sent a URL to the daemon. |
| `oauth.login`, `oauth.refresh` | An OAuth sign-in started or ended, or the host refreshed an OAuth token. |
| `token` | An API token was made or revoked, or the daemon refused a token. |
| `kit.phase`, `mcp.server` | A kit or an MCP server of a sandbox changed its state. |
| `org.policy` | The daemon loaded the organisation policy, or its state changed. |
| `agent.state` | The agent of a sandbox works, waits for the user, finished or failed. The record does not have the message of the agent. |
| `notification` | The daemon told the user about an agent, an approval or the end of a task. The record has the title, but not the message. |

A sink never gets an event of another type.

### Severity

The syslog and OTLP sinks give each record a severity:

| Event | Severity |
| --- | --- |
| An alert of kind `credential-misuse` or `org-policy` | error |
| Another alert | warning |
| A denied `network.decision` | notice |
| Each other event | info |

## Delivery and states

The daemon sends the records of a sink in batches of at most 512
records. It sends a batch 1 second after the first event arrived, or at
once when 512 events wait.

- When a send fails, the daemon keeps the batch and tries again. The wait
  starts at 1 second and doubles up to 60 seconds.
- When the queue of a sink is full, the sink drops the oldest event. The
  `queue` key sets the size of the queue (default 10000 events).
- When a sink fails for 5 minutes, the daemon sends the alert
  `event-sink`. While the sink fails, the daemon sends the alert again at
  most once in 10 minutes.
- When the daemon stops, it gives each sink up to 3 seconds to send the
  events that wait.

`sandpit system sinks ls` and `GET /v1/system/sinks` show each sink:

| Column | Meaning |
| --- | --- |
| `SOURCE` | `org` for a sink of the organisation policy, `settings` for a sink of the setting `event_sinks`. |
| `STATE` | `ok`, `failing` or `disabled`. |
| `DELIVERED` | The records that the sink sent. |
| `DROPPED` | The events that the sink lost because its queue was full. |
| `FAILED` | The sends that failed. |
| `QUEUED` | The events that wait. |
| `LAST SUCCESS` | The time of the last send that worked. |
| `ERROR` | Why the sink fails now, or why it is disabled. The API also gives the last error of a sink that works again. |

A sink is `disabled` when its entry is not valid, or when this version of
Sandpit does not have its type or format. A disabled sink gets no events.
The other sinks and the other settings continue to work. The daemon log and
`sandpit daemon reload` also tell why.

## Credentials of a sink

An `otlp` or `http` sink can send credential headers with each request,
for example an `Authorization` header or the API key of a collector. The
daemon keeps the values in its secret store, in the scope `system`. The
name is `sink-<name>` for a sink of the settings, and `org-sink-<name>`
for an organisation sink. No command, API answer, log message or record
shows a value.

To set the `Authorization` header of the sink `siem`:

1. Run the command:

   ```sh
   sandpit system sinks credential siem
   ```

2. Type the value when the command asks for it, for example
   `Bearer <token>`. The terminal does not show what you type.

To set more than one header, give each name with `--header`:

```sh
sandpit system sinks credential otel --header Authorization --header X-Scope-OrgID
```

To give the values from a script, use `--value-stdin`. The command reads
one line for each header, in the order of the `--header` flags:

```sh
printf 'Bearer %s\n' "$SIEM_TOKEN" | sandpit system sinks credential siem --value-stdin
```

To remove the credential:

```sh
sandpit system sinks credential siem --remove
```

- A new credential replaces all headers of the old credential.
- The sink uses the new credential at its next send. You do not have to
  reload the settings.
- The credential belongs to the sink name and to the source of the sink.
  When you rename a sink, set the credential again.
- An organisation sink and a sink of the settings with the same name have
  separate credentials. The command sets the credential of the sink that
  `sandpit system sinks ls` shows with the name. So the credential of a
  sink of the settings never goes to the endpoint of an organisation
  sink, and the credential of an organisation sink never goes to the
  endpoint of a sink of the settings.
- `--remove` removes the credential of the sink that has the name. When
  no sink has the name, it removes both credentials of the name.
- A credential has at most 16 headers. A header value has at most 8 KiB
  of printable ASCII.
- A header name has letters, digits, `.`, `_` and `-`. You cannot set
  headers that HTTP itself uses, such as `Host`, `Content-Type` or
  `User-Agent`, or names that start with `grpc-`.
- The gRPC protocol sends the headers as gRPC metadata, with the names in
  lower case.

`PUT /v1/system/sinks/{name}/credential` does the same with the API. It
needs the `admin` scope.

## Organisation sinks

An organisation policy can add sinks with the key `event_sinks`. The
entries have the same keys as the setting `event_sinks`.

```yaml
apiVersion: sandpit.dev/v1
kind: OrgPolicy
metadata:
  name: acme
  serial: 7
  issued: 2026-12-01T00:00:00Z
  expires: 2027-06-01T00:00:00Z
network:
  mode: open
event_sinks:
  - name: siem
    type: http
    endpoint: https://siem.acme.example/ingest/sandpit
    format: ocsf
```

- The sinks of the organisation come first. Their `SOURCE` is `org`.
- You cannot change or remove an organisation sink in the settings. When
  the settings have a sink with the same name, the organisation sink
  replaces it, and the daemon log tells this.
- The organisation sink does not use the credential of the sink of the
  settings that it replaces. That credential stays in the secret store.
  When the organisation sink stops, the sink of the settings uses its own
  credential again.
- The daemon reads the organisation sinks again when the policy changes
  and when you reload the settings.
- When the policy bundle is not valid or expires, the daemon keeps the
  organisation sinks that it has. When the bundle is removed, the daemon
  stops them.
- When the daemon starts with a bundle that is not valid or expired, no
  organisation sink runs until the daemon loads a valid bundle.
- The policy holds no secrets. To give an organisation sink a credential,
  use `sandpit system sinks credential` on each host while the organisation
  sink runs. A credential that you set before the organisation sink runs
  is the credential of a sink of the settings, and the organisation sink
  does not use it.

## Problems

| Problem | What to do |
| --- | --- |
| `STATE` is `failing` and `ERROR` tells that the daemon cannot connect. | Make sure that the host can reach the endpoint or the address. For `https://`, make sure that `tls_ca_file` holds the CA of the server, or that the system trusts it. |
| `ERROR` tells HTTP status 401 or 403, or tells that the collector refused the credential. | Set the credential of the sink again. See [Credentials of a sink](#credentials-of-a-sink). |
| `STATE` is `disabled`. | Read `ERROR`. Correct the entry with `sandpit settings edit`. |
| `DROPPED` grows. | The sink is too slow, or it failed for a long time. Make the `queue` larger, or select fewer `types`. |
| The daemon log says that the daemon lost events for all sinks. | The daemon made events faster than the sinks could take them. Select fewer `types`. |
| The file of a `jsonl` sink stays empty. | Make sure that the daemon user can write to the folder of `path`. |

The daemon log is in `~/.local/state/sandpit/sandpitd.log`, or use
`sandpit daemon logs`. See [Troubleshooting](troubleshooting.md).
