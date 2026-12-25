from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...models.sandbox_bundle_manifest import SandboxBundleManifest
from ...types import Response


def _get_kwargs(
    id: str,
) -> dict[str, Any]:

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/sandboxes/{id}/export/manifest".format(
            id=quote(str(id), safe=""),
        ),
    }

    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx2.Response
) -> Error | SandboxBundleManifest:
    if response.status_code == 200:
        response_200 = SandboxBundleManifest.from_dict(response.json())

        return response_200

    response_default = Error.from_dict(response.json())

    return response_default


def _build_response(
    *, client: AuthenticatedClient | Client, response: httpx2.Response
) -> Response[Error | SandboxBundleManifest]:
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
) -> Response[Error | SandboxBundleManifest]:
    """Get the move manifest of a sandbox.

     Returns the manifest that `exportSandbox` puts first in the bundle.
    A client sends it to `checkSandboxImport` on the target daemon
    before it moves the sandbox. The manifest has secret names, never
    secret values.

    Args:
        id (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | SandboxBundleManifest]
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
) -> Error | SandboxBundleManifest | None:
    """Get the move manifest of a sandbox.

     Returns the manifest that `exportSandbox` puts first in the bundle.
    A client sends it to `checkSandboxImport` on the target daemon
    before it moves the sandbox. The manifest has secret names, never
    secret values.

    Args:
        id (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | SandboxBundleManifest
    """

    return sync_detailed(
        id=id,
        client=client,
    ).parsed


async def asyncio_detailed(
    id: str,
    *,
    client: AuthenticatedClient | Client,
) -> Response[Error | SandboxBundleManifest]:
    """Get the move manifest of a sandbox.

     Returns the manifest that `exportSandbox` puts first in the bundle.
    A client sends it to `checkSandboxImport` on the target daemon
    before it moves the sandbox. The manifest has secret names, never
    secret values.

    Args:
        id (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | SandboxBundleManifest]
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
) -> Error | SandboxBundleManifest | None:
    """Get the move manifest of a sandbox.

     Returns the manifest that `exportSandbox` puts first in the bundle.
    A client sends it to `checkSandboxImport` on the target daemon
    before it moves the sandbox. The manifest has secret names, never
    secret values.

    Args:
        id (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | SandboxBundleManifest
    """

    return (
        await asyncio_detailed(
            id=id,
            client=client,
        )
    ).parsed
