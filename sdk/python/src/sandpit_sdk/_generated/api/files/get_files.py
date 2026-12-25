from http import HTTPStatus
from io import BytesIO
from typing import Any
from urllib.parse import quote

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...types import UNSET, File, Response, Unset


def _get_kwargs(
    id: str,
    *,
    follow_links: bool | Unset = False,
    path: str,
) -> dict[str, Any]:

    params: dict[str, Any] = {}

    params["follow_links"] = follow_links

    params["path"] = path

    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/sandboxes/{id}/files".format(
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
    follow_links: bool | Unset = False,
    path: str,
) -> Response[Error | File]:
    """Copy files out of a sandbox as a tar stream.

     The tar stream comes from the guest, so it is untrusted data. A client
    must refuse path traversal and links that point out of the target folder.

    Args:
        id (str):
        follow_links (bool | Unset):  Default: False.
        path (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | File]
    """

    kwargs = _get_kwargs(
        id=id,
        follow_links=follow_links,
        path=path,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    follow_links: bool | Unset = False,
    path: str,
) -> Error | File | None:
    """Copy files out of a sandbox as a tar stream.

     The tar stream comes from the guest, so it is untrusted data. A client
    must refuse path traversal and links that point out of the target folder.

    Args:
        id (str):
        follow_links (bool | Unset):  Default: False.
        path (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | File
    """

    return sync_detailed(
        id=id,
        client=client,
        follow_links=follow_links,
        path=path,
    ).parsed


async def asyncio_detailed(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    follow_links: bool | Unset = False,
    path: str,
) -> Response[Error | File]:
    """Copy files out of a sandbox as a tar stream.

     The tar stream comes from the guest, so it is untrusted data. A client
    must refuse path traversal and links that point out of the target folder.

    Args:
        id (str):
        follow_links (bool | Unset):  Default: False.
        path (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | File]
    """

    kwargs = _get_kwargs(
        id=id,
        follow_links=follow_links,
        path=path,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    follow_links: bool | Unset = False,
    path: str,
) -> Error | File | None:
    """Copy files out of a sandbox as a tar stream.

     The tar stream comes from the guest, so it is untrusted data. A client
    must refuse path traversal and links that point out of the target folder.

    Args:
        id (str):
        follow_links (bool | Unset):  Default: False.
        path (str):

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
            follow_links=follow_links,
            path=path,
        )
    ).parsed
