from http import HTTPStatus
from typing import Any, cast
from urllib.parse import quote

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...types import Response


def _get_kwargs(
    id: str,
    port: int,
) -> dict[str, Any]:

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/sandboxes/{id}/guest-ports/{port}/connect".format(
            id=quote(str(id), safe=""),
            port=quote(str(port), safe=""),
        ),
    }

    return _kwargs


def _parse_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Any | Error:
    if response.status_code == 101:
        response_101 = cast(Any, None)
        return response_101

    response_default = Error.from_dict(response.json())

    return response_default


def _build_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Response[Any | Error]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    id: str,
    port: int,
    *,
    client: AuthenticatedClient | Client,
) -> Response[Any | Error]:
    """Open a connection to a TCP port of a sandbox with a WebSocket.

     Upgrades the connection to a WebSocket and connects to the port on
    the loopback address of the sandbox. The daemon opens no port on its
    host. Each binary message carries bytes of one TCP connection, in
    each direction. An empty binary message tells that the sender sends
    no more bytes (a half close). When both sides sent it, the WebSocket
    closes with the status 1000. Another end is an abort of the
    connection. A text message closes the WebSocket with the status 1003.
    A message is at most 1 MiB.

    A port with no server gives `conflict` with the reason
    `port_closed`. A sandbox that does not run gives `conflict`. A
    sandbox with 128 open connections of this operation gives
    `too_many_requests`. An old guest agent gives `unavailable`: stop and
    start the sandbox to update it.

    A request with no WebSocket upgrade gives `invalid_argument` when the
    sandbox runs and can forward ports. So a client can find a problem of
    the sandbox before the first connection.

    Args:
        id (str):
        port (int):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Any | Error]
    """

    kwargs = _get_kwargs(
        id=id,
        port=port,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    id: str,
    port: int,
    *,
    client: AuthenticatedClient | Client,
) -> Any | Error | None:
    """Open a connection to a TCP port of a sandbox with a WebSocket.

     Upgrades the connection to a WebSocket and connects to the port on
    the loopback address of the sandbox. The daemon opens no port on its
    host. Each binary message carries bytes of one TCP connection, in
    each direction. An empty binary message tells that the sender sends
    no more bytes (a half close). When both sides sent it, the WebSocket
    closes with the status 1000. Another end is an abort of the
    connection. A text message closes the WebSocket with the status 1003.
    A message is at most 1 MiB.

    A port with no server gives `conflict` with the reason
    `port_closed`. A sandbox that does not run gives `conflict`. A
    sandbox with 128 open connections of this operation gives
    `too_many_requests`. An old guest agent gives `unavailable`: stop and
    start the sandbox to update it.

    A request with no WebSocket upgrade gives `invalid_argument` when the
    sandbox runs and can forward ports. So a client can find a problem of
    the sandbox before the first connection.

    Args:
        id (str):
        port (int):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Any | Error
    """

    return sync_detailed(
        id=id,
        port=port,
        client=client,
    ).parsed


async def asyncio_detailed(
    id: str,
    port: int,
    *,
    client: AuthenticatedClient | Client,
) -> Response[Any | Error]:
    """Open a connection to a TCP port of a sandbox with a WebSocket.

     Upgrades the connection to a WebSocket and connects to the port on
    the loopback address of the sandbox. The daemon opens no port on its
    host. Each binary message carries bytes of one TCP connection, in
    each direction. An empty binary message tells that the sender sends
    no more bytes (a half close). When both sides sent it, the WebSocket
    closes with the status 1000. Another end is an abort of the
    connection. A text message closes the WebSocket with the status 1003.
    A message is at most 1 MiB.

    A port with no server gives `conflict` with the reason
    `port_closed`. A sandbox that does not run gives `conflict`. A
    sandbox with 128 open connections of this operation gives
    `too_many_requests`. An old guest agent gives `unavailable`: stop and
    start the sandbox to update it.

    A request with no WebSocket upgrade gives `invalid_argument` when the
    sandbox runs and can forward ports. So a client can find a problem of
    the sandbox before the first connection.

    Args:
        id (str):
        port (int):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Any | Error]
    """

    kwargs = _get_kwargs(
        id=id,
        port=port,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    id: str,
    port: int,
    *,
    client: AuthenticatedClient | Client,
) -> Any | Error | None:
    """Open a connection to a TCP port of a sandbox with a WebSocket.

     Upgrades the connection to a WebSocket and connects to the port on
    the loopback address of the sandbox. The daemon opens no port on its
    host. Each binary message carries bytes of one TCP connection, in
    each direction. An empty binary message tells that the sender sends
    no more bytes (a half close). When both sides sent it, the WebSocket
    closes with the status 1000. Another end is an abort of the
    connection. A text message closes the WebSocket with the status 1003.
    A message is at most 1 MiB.

    A port with no server gives `conflict` with the reason
    `port_closed`. A sandbox that does not run gives `conflict`. A
    sandbox with 128 open connections of this operation gives
    `too_many_requests`. An old guest agent gives `unavailable`: stop and
    start the sandbox to update it.

    A request with no WebSocket upgrade gives `invalid_argument` when the
    sandbox runs and can forward ports. So a client can find a problem of
    the sandbox before the first connection.

    Args:
        id (str):
        port (int):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Any | Error
    """

    return (
        await asyncio_detailed(
            id=id,
            port=port,
            client=client,
        )
    ).parsed
