from http import HTTPStatus
from typing import Any, cast
from urllib.parse import quote

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...types import Response


def _get_kwargs(
    id: str,
) -> dict[str, Any]:

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/execs/{id}/attach".format(
            id=quote(str(id), safe=""),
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
    *,
    client: AuthenticatedClient | Client,
) -> Response[Any | Error]:
    """Attach to a command session with a WebSocket.

     Upgrades the connection to a WebSocket. Each binary message is one
    frame. The first byte is the frame type, and the other bytes are the
    payload:

    | Type | Name | Direction | Payload |
    | --- | --- | --- | --- |
    | 0 | stdin | client to daemon | Raw bytes |
    | 1 | stdout | daemon to client | Raw bytes |
    | 2 | stderr | daemon to client | Raw bytes |
    | 3 | resize | client to daemon | JSON `{"cols": 80, "rows": 24}` |
    | 4 | exit | daemon to client | JSON `{"exit_code": 0}`. The daemon then closes the WebSocket. |
    | 5 | close-stdin | client to daemon | Empty. Closes stdin of the command. |
    | 6 | signal | client to daemon | JSON `{"signal": "SIGINT"}` |

    For a TTY session, all output is stdout.

    Args:
        id (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Any | Error]
    """

    kwargs = _get_kwargs(
        id=id,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    id: str,
    *,
    client: AuthenticatedClient | Client,
) -> Any | Error | None:
    """Attach to a command session with a WebSocket.

     Upgrades the connection to a WebSocket. Each binary message is one
    frame. The first byte is the frame type, and the other bytes are the
    payload:

    | Type | Name | Direction | Payload |
    | --- | --- | --- | --- |
    | 0 | stdin | client to daemon | Raw bytes |
    | 1 | stdout | daemon to client | Raw bytes |
    | 2 | stderr | daemon to client | Raw bytes |
    | 3 | resize | client to daemon | JSON `{"cols": 80, "rows": 24}` |
    | 4 | exit | daemon to client | JSON `{"exit_code": 0}`. The daemon then closes the WebSocket. |
    | 5 | close-stdin | client to daemon | Empty. Closes stdin of the command. |
    | 6 | signal | client to daemon | JSON `{"signal": "SIGINT"}` |

    For a TTY session, all output is stdout.

    Args:
        id (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Any | Error
    """

    return sync_detailed(
        id=id,
        client=client,
    ).parsed


async def asyncio_detailed(
    id: str,
    *,
    client: AuthenticatedClient | Client,
) -> Response[Any | Error]:
    """Attach to a command session with a WebSocket.

     Upgrades the connection to a WebSocket. Each binary message is one
    frame. The first byte is the frame type, and the other bytes are the
    payload:

    | Type | Name | Direction | Payload |
    | --- | --- | --- | --- |
    | 0 | stdin | client to daemon | Raw bytes |
    | 1 | stdout | daemon to client | Raw bytes |
    | 2 | stderr | daemon to client | Raw bytes |
    | 3 | resize | client to daemon | JSON `{"cols": 80, "rows": 24}` |
    | 4 | exit | daemon to client | JSON `{"exit_code": 0}`. The daemon then closes the WebSocket. |
    | 5 | close-stdin | client to daemon | Empty. Closes stdin of the command. |
    | 6 | signal | client to daemon | JSON `{"signal": "SIGINT"}` |

    For a TTY session, all output is stdout.

    Args:
        id (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Any | Error]
    """

    kwargs = _get_kwargs(
        id=id,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    id: str,
    *,
    client: AuthenticatedClient | Client,
) -> Any | Error | None:
    """Attach to a command session with a WebSocket.

     Upgrades the connection to a WebSocket. Each binary message is one
    frame. The first byte is the frame type, and the other bytes are the
    payload:

    | Type | Name | Direction | Payload |
    | --- | --- | --- | --- |
    | 0 | stdin | client to daemon | Raw bytes |
    | 1 | stdout | daemon to client | Raw bytes |
    | 2 | stderr | daemon to client | Raw bytes |
    | 3 | resize | client to daemon | JSON `{"cols": 80, "rows": 24}` |
    | 4 | exit | daemon to client | JSON `{"exit_code": 0}`. The daemon then closes the WebSocket. |
    | 5 | close-stdin | client to daemon | Empty. Closes stdin of the command. |
    | 6 | signal | client to daemon | JSON `{"signal": "SIGINT"}` |

    For a TTY session, all output is stdout.

    Args:
        id (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Any | Error
    """

    return (
        await asyncio_detailed(
            id=id,
            client=client,
        )
    ).parsed
