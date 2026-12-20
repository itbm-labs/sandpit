from http import HTTPStatus
from io import BytesIO
from typing import Any
from urllib.parse import quote

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...models.export_sandbox_disk import ExportSandboxDisk
from ...types import UNSET, File, Response, Unset


def _get_kwargs(
    id: str,
    *,
    template: bool | Unset = True,
    disk: ExportSandboxDisk | Unset = UNSET,
) -> dict[str, Any]:

    params: dict[str, Any] = {}

    params["template"] = template

    json_disk: str | Unset = UNSET
    if not isinstance(disk, Unset):
        json_disk = disk.value

    params["disk"] = json_disk

    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/sandboxes/{id}/export".format(
            id=quote(str(id), safe=""),
        ),
        "params": params,
    }

    return _kwargs


def _parse_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Error | File:
    if response.status_code == 200:
        response_200 = File(payload=BytesIO(response.content))

        return response_200

    response_default = Error.from_dict(response.json())

    return response_default


def _build_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Response[Error | File]:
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
    template: bool | Unset = True,
    disk: ExportSandboxDisk | Unset = UNSET,
) -> Response[Error | File]:
    """Export a stopped sandbox as a move bundle.

     Streams the sandbox as a tar stream in the format `sandpit-move/1`.
    The first member is `sandpit-move.json`, the manifest. Then come
    the template blobs (with `template`) and the disk. A sandbox that
    is not stopped gives `conflict`. The bundle never has secret
    values.

    Args:
        id (str):
        template (bool | Unset):  Default: True.
        disk (ExportSandboxDisk | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | File]
    """

    kwargs = _get_kwargs(
        id=id,
        template=template,
        disk=disk,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    template: bool | Unset = True,
    disk: ExportSandboxDisk | Unset = UNSET,
) -> Error | File | None:
    """Export a stopped sandbox as a move bundle.

     Streams the sandbox as a tar stream in the format `sandpit-move/1`.
    The first member is `sandpit-move.json`, the manifest. Then come
    the template blobs (with `template`) and the disk. A sandbox that
    is not stopped gives `conflict`. The bundle never has secret
    values.

    Args:
        id (str):
        template (bool | Unset):  Default: True.
        disk (ExportSandboxDisk | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | File
    """

    return sync_detailed(
        id=id,
        client=client,
        template=template,
        disk=disk,
    ).parsed


async def asyncio_detailed(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    template: bool | Unset = True,
    disk: ExportSandboxDisk | Unset = UNSET,
) -> Response[Error | File]:
    """Export a stopped sandbox as a move bundle.

     Streams the sandbox as a tar stream in the format `sandpit-move/1`.
    The first member is `sandpit-move.json`, the manifest. Then come
    the template blobs (with `template`) and the disk. A sandbox that
    is not stopped gives `conflict`. The bundle never has secret
    values.

    Args:
        id (str):
        template (bool | Unset):  Default: True.
        disk (ExportSandboxDisk | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | File]
    """

    kwargs = _get_kwargs(
        id=id,
        template=template,
        disk=disk,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    template: bool | Unset = True,
    disk: ExportSandboxDisk | Unset = UNSET,
) -> Error | File | None:
    """Export a stopped sandbox as a move bundle.

     Streams the sandbox as a tar stream in the format `sandpit-move/1`.
    The first member is `sandpit-move.json`, the manifest. Then come
    the template blobs (with `template`) and the disk. A sandbox that
    is not stopped gives `conflict`. The bundle never has secret
    values.

    Args:
        id (str):
        template (bool | Unset):  Default: True.
        disk (ExportSandboxDisk | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | File
    """

    return (
        await asyncio_detailed(
            id=id,
            client=client,
            template=template,
            disk=disk,
        )
    ).parsed
