from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...models.sandbox_kit import SandboxKit
from ...types import Response


def _get_kwargs(
    id: str,
) -> dict[str, Any]:

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/sandboxes/{id}/kit".format(
            id=quote(str(id), safe=""),
        ),
    }

    return _kwargs


def _parse_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Error | SandboxKit:
    if response.status_code == 200:
        response_200 = SandboxKit.from_dict(response.json())

        return response_200

    response_default = Error.from_dict(response.json())

    return response_default


def _build_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Response[Error | SandboxKit]:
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
) -> Response[Error | SandboxKit]:
    """Get the kits of a sandbox.

     Returns the kit references of the sandbox, the lock, the selection
    record and the permission surface. A sandbox without kits gives
    `not_found`. The selection record and the surface come from the kit
    descriptors, so their text is untrusted. Show it only as escaped
    text.

    Args:
        id (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | SandboxKit]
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
) -> Error | SandboxKit | None:
    """Get the kits of a sandbox.

     Returns the kit references of the sandbox, the lock, the selection
    record and the permission surface. A sandbox without kits gives
    `not_found`. The selection record and the surface come from the kit
    descriptors, so their text is untrusted. Show it only as escaped
    text.

    Args:
        id (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | SandboxKit
    """

    return sync_detailed(
        id=id,
        client=client,
    ).parsed


async def asyncio_detailed(
    id: str,
    *,
    client: AuthenticatedClient | Client,
) -> Response[Error | SandboxKit]:
    """Get the kits of a sandbox.

     Returns the kit references of the sandbox, the lock, the selection
    record and the permission surface. A sandbox without kits gives
    `not_found`. The selection record and the surface come from the kit
    descriptors, so their text is untrusted. Show it only as escaped
    text.

    Args:
        id (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | SandboxKit]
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
) -> Error | SandboxKit | None:
    """Get the kits of a sandbox.

     Returns the kit references of the sandbox, the lock, the selection
    record and the permission surface. A sandbox without kits gives
    `not_found`. The selection record and the surface come from the kit
    descriptors, so their text is untrusted. Show it only as escaped
    text.

    Args:
        id (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | SandboxKit
    """

    return (
        await asyncio_detailed(
            id=id,
            client=client,
        )
    ).parsed
