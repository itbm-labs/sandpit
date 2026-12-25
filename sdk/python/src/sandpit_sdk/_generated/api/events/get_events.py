from http import HTTPStatus
from typing import Any

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...models.get_events_format import GetEventsFormat
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    types: str | Unset = UNSET,
    sandbox: str | Unset = UNSET,
    format_: GetEventsFormat | Unset = GetEventsFormat.GET_EVENTS_PARAMS_FORMAT_SANDPIT,
    shows_notifications: bool | Unset = UNSET,
    last_event_id: str | Unset = UNSET,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(last_event_id, Unset):
        headers["Last-Event-ID"] = last_event_id

    params: dict[str, Any] = {}

    params["types"] = types

    params["sandbox"] = sandbox

    json_format_: str | Unset = UNSET
    if not isinstance(format_, Unset):
        json_format_ = format_.value

    params["format"] = json_format_

    params["shows_notifications"] = shows_notifications

    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/events",
        "params": params,
    }

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Error | str:
    if response.status_code == 200:
        response_200 = response.text
        return response_200

    response_default = Error.from_dict(response.json())

    return response_default


def _build_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Response[Error | str]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    types: str | Unset = UNSET,
    sandbox: str | Unset = UNSET,
    format_: GetEventsFormat | Unset = GetEventsFormat.GET_EVENTS_PARAMS_FORMAT_SANDPIT,
    shows_notifications: bool | Unset = UNSET,
    last_event_id: str | Unset = UNSET,
) -> Response[Error | str]:
    """Stream events as server-sent events.

     Each SSE message has `id` (the sequence number), `event` (the event
    type) and `data` (an `Event` object as JSON). Send `Last-Event-ID` to
    continue after a sequence number. The event types are
    `sandbox.state`, `network.decision`, `approval.requested`,
    `approval.resolved`, `alert`, `operation`, `port.state`,
    `port.listen`, `ssh.signature`, `review`, `oauth.browser`,
    `oauth.login`,
    `oauth.refresh`, `token`, `kit.phase`, `ssh.session`, `mcp.server`,
    `org.policy`, `display.connected`, `display.disconnected`,
    `agent.state` and `notification`.

    With `format=ocsf`, the answer is not SSE: it is
    `application/x-ndjson`, with one OCSF 1.10.0 record on each line.
    The stream stays open in the same way. Below the scope `admin`, an
    `oauth.browser` event gives only the host.

    `port.state` tells that a published port changed its state. Its data
    has `sandbox`, `host_ip`, `host_port`, `guest_port`, `protocol`,
    `state` (`listening`, `stopped`, `failed` or `removed`) and `error`.

    `port.listen` tells that a program in a sandbox started or stopped
    to listen on a TCP port. The port is not published because of it.
    Its data has `sandbox`, `guest_port`, `state` (`open` or `closed`),
    `process` and `agent`, as in `ListeningPort`. The data comes from
    the guest.

    `ssh.signature` tells the result of a signature request through the
    forwarded SSH agent of a sandbox. Its data has `sandbox`,
    `fingerprint`, `comment`, `purpose`, `decision` and `scope`. It never
    has the data to sign.

    `review` tells that the daemon applied or discarded changes of a
    sandbox in review mode. Its data has `sandbox`, `action` (`apply` or
    `discard`), `applied`, `discarded`, `refused` and `conflicts`.

    `oauth.browser` tells what the daemon did with a URL that a program
    in a sandbox wanted to open in the browser of the host. Its data has
    `sandbox`, `decision` (`opened`, `not-opened`, `denied` or `asked`),
    `reason`, `host`, `path`, `login` (true for a login URL of a known
    provider), `redirect_port` and `url`. `url` is set only when
    `decision` is `not-opened` and `login` is true, so that the desktop
    app can open the URL.

    `oauth.login` tells the state of an OAuth login. Its data has `id`,
    `origin` (`host` or `sandbox`), `scope`, `service`, `state`
    (`started`, `succeeded`, `failed` or `cancelled`), `error` and
    `account_email`.

    `oauth.refresh` tells the result of a token refresh on the host. Its
    data has `scope`, `service`, `ok` and `error`.

    `token` tells that an API token was made, revoked or refused. Its
    data has `action` (`created`, `revoked` or `refused`), `id`,
    `name`, `scope` and `transport`. It never has the token value.

    `kit.phase` tells the progress of the kits of a sandbox. Its data
    has `sandbox`, `phase` (`install` or `runtime`), `step`, `state`
    (`started`, `done` or `failed`) and `error`.

    `ssh.session` tells that an SSH connection to a sandbox opened or
    closed. Its data has `sandbox`, `session`, `state` (`opened` or
    `closed`), `bytes_in`, `bytes_out`, `duration_ms` and `error`. It
    never has SSH data.

    `mcp.server` tells the state of an MCP server for a sandbox. Its
    data has `sandbox`, `server`, `state` and `error`.

    `org.policy` tells that the organisation policy changed. Its data
    has `state`, `name`, `serial` and `error`.

    `display.connected` and `display.disconnected` tell that a viewer
    connected to the display of a sandbox, or that the connection
    ended. Their data has `sandbox`, `viewer`, `client` (the token
    name, the certificate subject or the transport of the API client),
    `viewers` (the open viewers after the change), `bytes_in`,
    `bytes_out`, `duration_ms` and `error`. They never have RFB data.

    `agent.state` tells that the agent of a sandbox changed its state.
    Its data has `sandbox`, `agent`, `state` and `previous` (values of
    `AgentState`), `since`, `source` and `guess` (see `AgentStatus`), and
    `message`. `previous` is not set for the first state after a start
    of the sandbox or of the daemon.

    `notification` tells the user something about an agent or a task,
    for example that an agent waits. The settings select the events. Its
    data has `sandbox`, or `task` (the name) for the end of a task,
    `agent`, `event` (`waiting-permission`, `waiting-input`,
    `finished`, `failed`, `idle` or `approval`), `title`, `message`,
    `shown_by` and `terminal`. `shown_by` is `app` when the desktop app
    shows the notification, `desktop` when the daemon showed it on the
    desktop of its host, and `none` when no desktop shows it. `terminal`
    is true when a terminal that is attached to the agent must show it.

    A `kit` approval uses the events `approval.requested` and
    `approval.resolved` with the kind `kit`.

    An `alert` with the kind `oauth-needs-login` tells that the tokens of
    an OAuth login do not work any more. Sign in again. These alert
    kinds are also possible: `org-policy` (the organisation policy is
    not valid, has expired, or expires in less than 7 days),
    `event-sink` (an event sink failed for 5 minutes),
    `credential-helper` (a credential helper failed or did not answer
    in time), `driver-plugin` (a driver plug-in stopped or failed its
    health check), `auth-blocked` (20 failed authentications in one
    minute from one source), `credential-rate` (a credential binding
    of a sandbox is over its rate limit), `credential-rejected` (a
    server refused a stored secret, for example with HTTP 401),
    `own-credential` (a sandbox used a credential that is not from the
    gateway, and `credentials.only_injected` is on) and `auto-remove`
    (the daemon did not remove a sandbox with `auto_remove` after its
    stop).

    No event has a token, an authorisation code or the content of a
    file.

    Args:
        types (str | Unset):
        sandbox (str | Unset):
        format_ (GetEventsFormat | Unset):  Default:
            GetEventsFormat.GET_EVENTS_PARAMS_FORMAT_SANDPIT.
        shows_notifications (bool | Unset):
        last_event_id (str | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | str]
    """

    kwargs = _get_kwargs(
        types=types,
        sandbox=sandbox,
        format_=format_,
        shows_notifications=shows_notifications,
        last_event_id=last_event_id,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    *,
    client: AuthenticatedClient | Client,
    types: str | Unset = UNSET,
    sandbox: str | Unset = UNSET,
    format_: GetEventsFormat | Unset = GetEventsFormat.GET_EVENTS_PARAMS_FORMAT_SANDPIT,
    shows_notifications: bool | Unset = UNSET,
    last_event_id: str | Unset = UNSET,
) -> Error | str | None:
    """Stream events as server-sent events.

     Each SSE message has `id` (the sequence number), `event` (the event
    type) and `data` (an `Event` object as JSON). Send `Last-Event-ID` to
    continue after a sequence number. The event types are
    `sandbox.state`, `network.decision`, `approval.requested`,
    `approval.resolved`, `alert`, `operation`, `port.state`,
    `port.listen`, `ssh.signature`, `review`, `oauth.browser`,
    `oauth.login`,
    `oauth.refresh`, `token`, `kit.phase`, `ssh.session`, `mcp.server`,
    `org.policy`, `display.connected`, `display.disconnected`,
    `agent.state` and `notification`.

    With `format=ocsf`, the answer is not SSE: it is
    `application/x-ndjson`, with one OCSF 1.10.0 record on each line.
    The stream stays open in the same way. Below the scope `admin`, an
    `oauth.browser` event gives only the host.

    `port.state` tells that a published port changed its state. Its data
    has `sandbox`, `host_ip`, `host_port`, `guest_port`, `protocol`,
    `state` (`listening`, `stopped`, `failed` or `removed`) and `error`.

    `port.listen` tells that a program in a sandbox started or stopped
    to listen on a TCP port. The port is not published because of it.
    Its data has `sandbox`, `guest_port`, `state` (`open` or `closed`),
    `process` and `agent`, as in `ListeningPort`. The data comes from
    the guest.

    `ssh.signature` tells the result of a signature request through the
    forwarded SSH agent of a sandbox. Its data has `sandbox`,
    `fingerprint`, `comment`, `purpose`, `decision` and `scope`. It never
    has the data to sign.

    `review` tells that the daemon applied or discarded changes of a
    sandbox in review mode. Its data has `sandbox`, `action` (`apply` or
    `discard`), `applied`, `discarded`, `refused` and `conflicts`.

    `oauth.browser` tells what the daemon did with a URL that a program
    in a sandbox wanted to open in the browser of the host. Its data has
    `sandbox`, `decision` (`opened`, `not-opened`, `denied` or `asked`),
    `reason`, `host`, `path`, `login` (true for a login URL of a known
    provider), `redirect_port` and `url`. `url` is set only when
    `decision` is `not-opened` and `login` is true, so that the desktop
    app can open the URL.

    `oauth.login` tells the state of an OAuth login. Its data has `id`,
    `origin` (`host` or `sandbox`), `scope`, `service`, `state`
    (`started`, `succeeded`, `failed` or `cancelled`), `error` and
    `account_email`.

    `oauth.refresh` tells the result of a token refresh on the host. Its
    data has `scope`, `service`, `ok` and `error`.

    `token` tells that an API token was made, revoked or refused. Its
    data has `action` (`created`, `revoked` or `refused`), `id`,
    `name`, `scope` and `transport`. It never has the token value.

    `kit.phase` tells the progress of the kits of a sandbox. Its data
    has `sandbox`, `phase` (`install` or `runtime`), `step`, `state`
    (`started`, `done` or `failed`) and `error`.

    `ssh.session` tells that an SSH connection to a sandbox opened or
    closed. Its data has `sandbox`, `session`, `state` (`opened` or
    `closed`), `bytes_in`, `bytes_out`, `duration_ms` and `error`. It
    never has SSH data.

    `mcp.server` tells the state of an MCP server for a sandbox. Its
    data has `sandbox`, `server`, `state` and `error`.

    `org.policy` tells that the organisation policy changed. Its data
    has `state`, `name`, `serial` and `error`.

    `display.connected` and `display.disconnected` tell that a viewer
    connected to the display of a sandbox, or that the connection
    ended. Their data has `sandbox`, `viewer`, `client` (the token
    name, the certificate subject or the transport of the API client),
    `viewers` (the open viewers after the change), `bytes_in`,
    `bytes_out`, `duration_ms` and `error`. They never have RFB data.

    `agent.state` tells that the agent of a sandbox changed its state.
    Its data has `sandbox`, `agent`, `state` and `previous` (values of
    `AgentState`), `since`, `source` and `guess` (see `AgentStatus`), and
    `message`. `previous` is not set for the first state after a start
    of the sandbox or of the daemon.

    `notification` tells the user something about an agent or a task,
    for example that an agent waits. The settings select the events. Its
    data has `sandbox`, or `task` (the name) for the end of a task,
    `agent`, `event` (`waiting-permission`, `waiting-input`,
    `finished`, `failed`, `idle` or `approval`), `title`, `message`,
    `shown_by` and `terminal`. `shown_by` is `app` when the desktop app
    shows the notification, `desktop` when the daemon showed it on the
    desktop of its host, and `none` when no desktop shows it. `terminal`
    is true when a terminal that is attached to the agent must show it.

    A `kit` approval uses the events `approval.requested` and
    `approval.resolved` with the kind `kit`.

    An `alert` with the kind `oauth-needs-login` tells that the tokens of
    an OAuth login do not work any more. Sign in again. These alert
    kinds are also possible: `org-policy` (the organisation policy is
    not valid, has expired, or expires in less than 7 days),
    `event-sink` (an event sink failed for 5 minutes),
    `credential-helper` (a credential helper failed or did not answer
    in time), `driver-plugin` (a driver plug-in stopped or failed its
    health check), `auth-blocked` (20 failed authentications in one
    minute from one source), `credential-rate` (a credential binding
    of a sandbox is over its rate limit), `credential-rejected` (a
    server refused a stored secret, for example with HTTP 401),
    `own-credential` (a sandbox used a credential that is not from the
    gateway, and `credentials.only_injected` is on) and `auto-remove`
    (the daemon did not remove a sandbox with `auto_remove` after its
    stop).

    No event has a token, an authorisation code or the content of a
    file.

    Args:
        types (str | Unset):
        sandbox (str | Unset):
        format_ (GetEventsFormat | Unset):  Default:
            GetEventsFormat.GET_EVENTS_PARAMS_FORMAT_SANDPIT.
        shows_notifications (bool | Unset):
        last_event_id (str | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | str
    """

    return sync_detailed(
        client=client,
        types=types,
        sandbox=sandbox,
        format_=format_,
        shows_notifications=shows_notifications,
        last_event_id=last_event_id,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    types: str | Unset = UNSET,
    sandbox: str | Unset = UNSET,
    format_: GetEventsFormat | Unset = GetEventsFormat.GET_EVENTS_PARAMS_FORMAT_SANDPIT,
    shows_notifications: bool | Unset = UNSET,
    last_event_id: str | Unset = UNSET,
) -> Response[Error | str]:
    """Stream events as server-sent events.

     Each SSE message has `id` (the sequence number), `event` (the event
    type) and `data` (an `Event` object as JSON). Send `Last-Event-ID` to
    continue after a sequence number. The event types are
    `sandbox.state`, `network.decision`, `approval.requested`,
    `approval.resolved`, `alert`, `operation`, `port.state`,
    `port.listen`, `ssh.signature`, `review`, `oauth.browser`,
    `oauth.login`,
    `oauth.refresh`, `token`, `kit.phase`, `ssh.session`, `mcp.server`,
    `org.policy`, `display.connected`, `display.disconnected`,
    `agent.state` and `notification`.

    With `format=ocsf`, the answer is not SSE: it is
    `application/x-ndjson`, with one OCSF 1.10.0 record on each line.
    The stream stays open in the same way. Below the scope `admin`, an
    `oauth.browser` event gives only the host.

    `port.state` tells that a published port changed its state. Its data
    has `sandbox`, `host_ip`, `host_port`, `guest_port`, `protocol`,
    `state` (`listening`, `stopped`, `failed` or `removed`) and `error`.

    `port.listen` tells that a program in a sandbox started or stopped
    to listen on a TCP port. The port is not published because of it.
    Its data has `sandbox`, `guest_port`, `state` (`open` or `closed`),
    `process` and `agent`, as in `ListeningPort`. The data comes from
    the guest.

    `ssh.signature` tells the result of a signature request through the
    forwarded SSH agent of a sandbox. Its data has `sandbox`,
    `fingerprint`, `comment`, `purpose`, `decision` and `scope`. It never
    has the data to sign.

    `review` tells that the daemon applied or discarded changes of a
    sandbox in review mode. Its data has `sandbox`, `action` (`apply` or
    `discard`), `applied`, `discarded`, `refused` and `conflicts`.

    `oauth.browser` tells what the daemon did with a URL that a program
    in a sandbox wanted to open in the browser of the host. Its data has
    `sandbox`, `decision` (`opened`, `not-opened`, `denied` or `asked`),
    `reason`, `host`, `path`, `login` (true for a login URL of a known
    provider), `redirect_port` and `url`. `url` is set only when
    `decision` is `not-opened` and `login` is true, so that the desktop
    app can open the URL.

    `oauth.login` tells the state of an OAuth login. Its data has `id`,
    `origin` (`host` or `sandbox`), `scope`, `service`, `state`
    (`started`, `succeeded`, `failed` or `cancelled`), `error` and
    `account_email`.

    `oauth.refresh` tells the result of a token refresh on the host. Its
    data has `scope`, `service`, `ok` and `error`.

    `token` tells that an API token was made, revoked or refused. Its
    data has `action` (`created`, `revoked` or `refused`), `id`,
    `name`, `scope` and `transport`. It never has the token value.

    `kit.phase` tells the progress of the kits of a sandbox. Its data
    has `sandbox`, `phase` (`install` or `runtime`), `step`, `state`
    (`started`, `done` or `failed`) and `error`.

    `ssh.session` tells that an SSH connection to a sandbox opened or
    closed. Its data has `sandbox`, `session`, `state` (`opened` or
    `closed`), `bytes_in`, `bytes_out`, `duration_ms` and `error`. It
    never has SSH data.

    `mcp.server` tells the state of an MCP server for a sandbox. Its
    data has `sandbox`, `server`, `state` and `error`.

    `org.policy` tells that the organisation policy changed. Its data
    has `state`, `name`, `serial` and `error`.

    `display.connected` and `display.disconnected` tell that a viewer
    connected to the display of a sandbox, or that the connection
    ended. Their data has `sandbox`, `viewer`, `client` (the token
    name, the certificate subject or the transport of the API client),
    `viewers` (the open viewers after the change), `bytes_in`,
    `bytes_out`, `duration_ms` and `error`. They never have RFB data.

    `agent.state` tells that the agent of a sandbox changed its state.
    Its data has `sandbox`, `agent`, `state` and `previous` (values of
    `AgentState`), `since`, `source` and `guess` (see `AgentStatus`), and
    `message`. `previous` is not set for the first state after a start
    of the sandbox or of the daemon.

    `notification` tells the user something about an agent or a task,
    for example that an agent waits. The settings select the events. Its
    data has `sandbox`, or `task` (the name) for the end of a task,
    `agent`, `event` (`waiting-permission`, `waiting-input`,
    `finished`, `failed`, `idle` or `approval`), `title`, `message`,
    `shown_by` and `terminal`. `shown_by` is `app` when the desktop app
    shows the notification, `desktop` when the daemon showed it on the
    desktop of its host, and `none` when no desktop shows it. `terminal`
    is true when a terminal that is attached to the agent must show it.

    A `kit` approval uses the events `approval.requested` and
    `approval.resolved` with the kind `kit`.

    An `alert` with the kind `oauth-needs-login` tells that the tokens of
    an OAuth login do not work any more. Sign in again. These alert
    kinds are also possible: `org-policy` (the organisation policy is
    not valid, has expired, or expires in less than 7 days),
    `event-sink` (an event sink failed for 5 minutes),
    `credential-helper` (a credential helper failed or did not answer
    in time), `driver-plugin` (a driver plug-in stopped or failed its
    health check), `auth-blocked` (20 failed authentications in one
    minute from one source), `credential-rate` (a credential binding
    of a sandbox is over its rate limit), `credential-rejected` (a
    server refused a stored secret, for example with HTTP 401),
    `own-credential` (a sandbox used a credential that is not from the
    gateway, and `credentials.only_injected` is on) and `auto-remove`
    (the daemon did not remove a sandbox with `auto_remove` after its
    stop).

    No event has a token, an authorisation code or the content of a
    file.

    Args:
        types (str | Unset):
        sandbox (str | Unset):
        format_ (GetEventsFormat | Unset):  Default:
            GetEventsFormat.GET_EVENTS_PARAMS_FORMAT_SANDPIT.
        shows_notifications (bool | Unset):
        last_event_id (str | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | str]
    """

    kwargs = _get_kwargs(
        types=types,
        sandbox=sandbox,
        format_=format_,
        shows_notifications=shows_notifications,
        last_event_id=last_event_id,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    types: str | Unset = UNSET,
    sandbox: str | Unset = UNSET,
    format_: GetEventsFormat | Unset = GetEventsFormat.GET_EVENTS_PARAMS_FORMAT_SANDPIT,
    shows_notifications: bool | Unset = UNSET,
    last_event_id: str | Unset = UNSET,
) -> Error | str | None:
    """Stream events as server-sent events.

     Each SSE message has `id` (the sequence number), `event` (the event
    type) and `data` (an `Event` object as JSON). Send `Last-Event-ID` to
    continue after a sequence number. The event types are
    `sandbox.state`, `network.decision`, `approval.requested`,
    `approval.resolved`, `alert`, `operation`, `port.state`,
    `port.listen`, `ssh.signature`, `review`, `oauth.browser`,
    `oauth.login`,
    `oauth.refresh`, `token`, `kit.phase`, `ssh.session`, `mcp.server`,
    `org.policy`, `display.connected`, `display.disconnected`,
    `agent.state` and `notification`.

    With `format=ocsf`, the answer is not SSE: it is
    `application/x-ndjson`, with one OCSF 1.10.0 record on each line.
    The stream stays open in the same way. Below the scope `admin`, an
    `oauth.browser` event gives only the host.

    `port.state` tells that a published port changed its state. Its data
    has `sandbox`, `host_ip`, `host_port`, `guest_port`, `protocol`,
    `state` (`listening`, `stopped`, `failed` or `removed`) and `error`.

    `port.listen` tells that a program in a sandbox started or stopped
    to listen on a TCP port. The port is not published because of it.
    Its data has `sandbox`, `guest_port`, `state` (`open` or `closed`),
    `process` and `agent`, as in `ListeningPort`. The data comes from
    the guest.

    `ssh.signature` tells the result of a signature request through the
    forwarded SSH agent of a sandbox. Its data has `sandbox`,
    `fingerprint`, `comment`, `purpose`, `decision` and `scope`. It never
    has the data to sign.

    `review` tells that the daemon applied or discarded changes of a
    sandbox in review mode. Its data has `sandbox`, `action` (`apply` or
    `discard`), `applied`, `discarded`, `refused` and `conflicts`.

    `oauth.browser` tells what the daemon did with a URL that a program
    in a sandbox wanted to open in the browser of the host. Its data has
    `sandbox`, `decision` (`opened`, `not-opened`, `denied` or `asked`),
    `reason`, `host`, `path`, `login` (true for a login URL of a known
    provider), `redirect_port` and `url`. `url` is set only when
    `decision` is `not-opened` and `login` is true, so that the desktop
    app can open the URL.

    `oauth.login` tells the state of an OAuth login. Its data has `id`,
    `origin` (`host` or `sandbox`), `scope`, `service`, `state`
    (`started`, `succeeded`, `failed` or `cancelled`), `error` and
    `account_email`.

    `oauth.refresh` tells the result of a token refresh on the host. Its
    data has `scope`, `service`, `ok` and `error`.

    `token` tells that an API token was made, revoked or refused. Its
    data has `action` (`created`, `revoked` or `refused`), `id`,
    `name`, `scope` and `transport`. It never has the token value.

    `kit.phase` tells the progress of the kits of a sandbox. Its data
    has `sandbox`, `phase` (`install` or `runtime`), `step`, `state`
    (`started`, `done` or `failed`) and `error`.

    `ssh.session` tells that an SSH connection to a sandbox opened or
    closed. Its data has `sandbox`, `session`, `state` (`opened` or
    `closed`), `bytes_in`, `bytes_out`, `duration_ms` and `error`. It
    never has SSH data.

    `mcp.server` tells the state of an MCP server for a sandbox. Its
    data has `sandbox`, `server`, `state` and `error`.

    `org.policy` tells that the organisation policy changed. Its data
    has `state`, `name`, `serial` and `error`.

    `display.connected` and `display.disconnected` tell that a viewer
    connected to the display of a sandbox, or that the connection
    ended. Their data has `sandbox`, `viewer`, `client` (the token
    name, the certificate subject or the transport of the API client),
    `viewers` (the open viewers after the change), `bytes_in`,
    `bytes_out`, `duration_ms` and `error`. They never have RFB data.

    `agent.state` tells that the agent of a sandbox changed its state.
    Its data has `sandbox`, `agent`, `state` and `previous` (values of
    `AgentState`), `since`, `source` and `guess` (see `AgentStatus`), and
    `message`. `previous` is not set for the first state after a start
    of the sandbox or of the daemon.

    `notification` tells the user something about an agent or a task,
    for example that an agent waits. The settings select the events. Its
    data has `sandbox`, or `task` (the name) for the end of a task,
    `agent`, `event` (`waiting-permission`, `waiting-input`,
    `finished`, `failed`, `idle` or `approval`), `title`, `message`,
    `shown_by` and `terminal`. `shown_by` is `app` when the desktop app
    shows the notification, `desktop` when the daemon showed it on the
    desktop of its host, and `none` when no desktop shows it. `terminal`
    is true when a terminal that is attached to the agent must show it.

    A `kit` approval uses the events `approval.requested` and
    `approval.resolved` with the kind `kit`.

    An `alert` with the kind `oauth-needs-login` tells that the tokens of
    an OAuth login do not work any more. Sign in again. These alert
    kinds are also possible: `org-policy` (the organisation policy is
    not valid, has expired, or expires in less than 7 days),
    `event-sink` (an event sink failed for 5 minutes),
    `credential-helper` (a credential helper failed or did not answer
    in time), `driver-plugin` (a driver plug-in stopped or failed its
    health check), `auth-blocked` (20 failed authentications in one
    minute from one source), `credential-rate` (a credential binding
    of a sandbox is over its rate limit), `credential-rejected` (a
    server refused a stored secret, for example with HTTP 401),
    `own-credential` (a sandbox used a credential that is not from the
    gateway, and `credentials.only_injected` is on) and `auto-remove`
    (the daemon did not remove a sandbox with `auto_remove` after its
    stop).

    No event has a token, an authorisation code or the content of a
    file.

    Args:
        types (str | Unset):
        sandbox (str | Unset):
        format_ (GetEventsFormat | Unset):  Default:
            GetEventsFormat.GET_EVENTS_PARAMS_FORMAT_SANDPIT.
        shows_notifications (bool | Unset):
        last_event_id (str | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | str
    """

    return (
        await asyncio_detailed(
            client=client,
            types=types,
            sandbox=sandbox,
            format_=format_,
            shows_notifications=shows_notifications,
            last_event_id=last_event_id,
        )
    ).parsed
