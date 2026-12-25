from http import HTTPStatus
from typing import Any

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...models.package_cache_list import PackageCacheList
from ...types import Response


def _get_kwargs() -> dict[str, Any]:

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/caches",
    }

    return _kwargs


def _parse_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Error | PackageCacheList:
    if response.status_code == 200:
        response_200 = PackageCacheList.from_dict(response.json())

        return response_200

    response_default = Error.from_dict(response.json())

    return response_default


def _build_response(
    *, client: AuthenticatedClient | Client, response: httpx2.Response
) -> Response[Error | PackageCacheList]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
) -> Response[Error | PackageCacheList]:
    """List the package caches.

     A package cache keeps the downloads of a package manager on the
    host, and sandboxes share it (see `caches` in the create request).
    It stays when you remove its sandboxes. The daemon reads each file
    name to find the size, so this call can take some seconds.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | PackageCacheList]
    """

    kwargs = _get_kwargs()

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    *,
    client: AuthenticatedClient | Client,
) -> Error | PackageCacheList | None:
    """List the package caches.

     A package cache keeps the downloads of a package manager on the
    host, and sandboxes share it (see `caches` in the create request).
    It stays when you remove its sandboxes. The daemon reads each file
    name to find the size, so this call can take some seconds.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | PackageCacheList
    """

    return sync_detailed(
        client=client,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
) -> Response[Error | PackageCacheList]:
    """List the package caches.

     A package cache keeps the downloads of a package manager on the
    host, and sandboxes share it (see `caches` in the create request).
    It stays when you remove its sandboxes. The daemon reads each file
    name to find the size, so this call can take some seconds.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | PackageCacheList]
    """

    kwargs = _get_kwargs()

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
) -> Error | PackageCacheList | None:
    """List the package caches.

     A package cache keeps the downloads of a package manager on the
    host, and sandboxes share it (see `caches` in the create request).
    It stays when you remove its sandboxes. The daemon reads each file
    name to find the size, so this call can take some seconds.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | PackageCacheList
    """

    return (
        await asyncio_detailed(
            client=client,
        )
    ).parsed
