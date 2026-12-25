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
        "url": "/v1/sandboxes/{id}/display/connect".format(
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
    """Open a VNC connection to the display of a sandbox with a WebSocket.

     Upgrades the connection to a WebSocket. Each binary message carries
    bytes of one RFB (VNC) connection, in each direction. A text
    message closes the WebSocket with the status 1003. The VNC server
    in the guest uses the security type None: the API access check is
    the authentication. The daemon does not read the RFB data.

    A sandbox with no display gives `conflict` with the reason
    `display_off`. A sandbox that does not run gives `conflict`. A
    sandbox with 4 open viewers gives `too_many_requests`. An
    organisation policy that does not allow the display gives
    `forbidden` with the reason `org_locked`. A VNC server that is not
    ready, or an old guest agent, gives `unavailable`.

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
    """Open a VNC connection to the display of a sandbox with a WebSocket.

     Upgrades the connection to a WebSocket. Each binary message carries
    bytes of one RFB (VNC) connection, in each direction. A text
    message closes the WebSocket with the status 1003. The VNC server
    in the guest uses the security type None: the API access check is
    the authentication. The daemon does not read the RFB data.

    A sandbox with no display gives `conflict` with the reason
    `display_off`. A sandbox that does not run gives `conflict`. A
    sandbox with 4 open viewers gives `too_many_requests`. An
    organisation policy that does not allow the display gives
    `forbidden` with the reason `org_locked`. A VNC server that is not
    ready, or an old guest agent, gives `unavailable`.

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
    """Open a VNC connection to the display of a sandbox with a WebSocket.

     Upgrades the connection to a WebSocket. Each binary message carries
    bytes of one RFB (VNC) connection, in each direction. A text
    message closes the WebSocket with the status 1003. The VNC server
    in the guest uses the security type None: the API access check is
    the authentication. The daemon does not read the RFB data.

    A sandbox with no display gives `conflict` with the reason
    `display_off`. A sandbox that does not run gives `conflict`. A
    sandbox with 4 open viewers gives `too_many_requests`. An
    organisation policy that does not allow the display gives
    `forbidden` with the reason `org_locked`. A VNC server that is not
    ready, or an old guest agent, gives `unavailable`.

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
    """Open a VNC connection to the display of a sandbox with a WebSocket.

     Upgrades the connection to a WebSocket. Each binary message carries
    bytes of one RFB (VNC) connection, in each direction. A text
    message closes the WebSocket with the status 1003. The VNC server
    in the guest uses the security type None: the API access check is
    the authentication. The daemon does not read the RFB data.

    A sandbox with no display gives `conflict` with the reason
    `display_off`. A sandbox that does not run gives `conflict`. A
    sandbox with 4 open viewers gives `too_many_requests`. An
    organisation policy that does not allow the display gives
    `forbidden` with the reason `org_locked`. A VNC server that is not
    ready, or an old guest agent, gives `unavailable`.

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
