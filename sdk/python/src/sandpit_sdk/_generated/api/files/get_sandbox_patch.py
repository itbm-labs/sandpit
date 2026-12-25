from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...types import UNSET, Response, Unset


def _get_kwargs(
    id: str,
    *,
    path: list[str] | Unset = UNSET,
    context: int | Unset = 3,
    binary: bool | Unset = False,
    git: bool | Unset = False,
    ignored: bool | Unset = False,
) -> dict[str, Any]:

    params: dict[str, Any] = {}

    json_path: list[str] | Unset = UNSET
    if not isinstance(path, Unset):
        json_path = path

    params["path"] = json_path

    params["context"] = context

    params["binary"] = binary

    params["git"] = git

    params["ignored"] = ignored

    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/sandboxes/{id}/diff/patch".format(
            id=quote(str(id), safe=""),
        ),
        "params": params,
    }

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
    id: str,
    *,
    client: AuthenticatedClient | Client,
    path: list[str] | Unset = UNSET,
    context: int | Unset = 3,
    binary: bool | Unset = False,
    git: bool | Unset = False,
    ignored: bool | Unset = False,
) -> Response[Error | str]:
    """Get the changes of a sandbox in review or clone mode as a patch.

     Streams the changes as a patch in the format of `git diff`. `git
    apply` can read it. The daemon finds the changes and reads the first
    4 MiB of the patch before it sends the status, so an error in that
    part comes as a normal error answer. When a larger patch fails after
    its first 4 MiB, the daemon breaks the connection. Do not use a
    patch that you could not read to the end.

    The body comes from the guest, so it is untrusted data. On a
    terminal, show control characters only in escaped form.

    Args:
        id (str):
        path (list[str] | Unset):
        context (int | Unset):  Default: 3.
        binary (bool | Unset):  Default: False.
        git (bool | Unset):  Default: False.
        ignored (bool | Unset):  Default: False.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | str]
    """

    kwargs = _get_kwargs(
        id=id,
        path=path,
        context=context,
        binary=binary,
        git=git,
        ignored=ignored,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    path: list[str] | Unset = UNSET,
    context: int | Unset = 3,
    binary: bool | Unset = False,
    git: bool | Unset = False,
    ignored: bool | Unset = False,
) -> Error | str | None:
    """Get the changes of a sandbox in review or clone mode as a patch.

     Streams the changes as a patch in the format of `git diff`. `git
    apply` can read it. The daemon finds the changes and reads the first
    4 MiB of the patch before it sends the status, so an error in that
    part comes as a normal error answer. When a larger patch fails after
    its first 4 MiB, the daemon breaks the connection. Do not use a
    patch that you could not read to the end.

    The body comes from the guest, so it is untrusted data. On a
    terminal, show control characters only in escaped form.

    Args:
        id (str):
        path (list[str] | Unset):
        context (int | Unset):  Default: 3.
        binary (bool | Unset):  Default: False.
        git (bool | Unset):  Default: False.
        ignored (bool | Unset):  Default: False.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | str
    """

    return sync_detailed(
        id=id,
        client=client,
        path=path,
        context=context,
        binary=binary,
        git=git,
        ignored=ignored,
    ).parsed


async def asyncio_detailed(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    path: list[str] | Unset = UNSET,
    context: int | Unset = 3,
    binary: bool | Unset = False,
    git: bool | Unset = False,
    ignored: bool | Unset = False,
) -> Response[Error | str]:
    """Get the changes of a sandbox in review or clone mode as a patch.

     Streams the changes as a patch in the format of `git diff`. `git
    apply` can read it. The daemon finds the changes and reads the first
    4 MiB of the patch before it sends the status, so an error in that
    part comes as a normal error answer. When a larger patch fails after
    its first 4 MiB, the daemon breaks the connection. Do not use a
    patch that you could not read to the end.

    The body comes from the guest, so it is untrusted data. On a
    terminal, show control characters only in escaped form.

    Args:
        id (str):
        path (list[str] | Unset):
        context (int | Unset):  Default: 3.
        binary (bool | Unset):  Default: False.
        git (bool | Unset):  Default: False.
        ignored (bool | Unset):  Default: False.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | str]
    """

    kwargs = _get_kwargs(
        id=id,
        path=path,
        context=context,
        binary=binary,
        git=git,
        ignored=ignored,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    path: list[str] | Unset = UNSET,
    context: int | Unset = 3,
    binary: bool | Unset = False,
    git: bool | Unset = False,
    ignored: bool | Unset = False,
) -> Error | str | None:
    """Get the changes of a sandbox in review or clone mode as a patch.

     Streams the changes as a patch in the format of `git diff`. `git
    apply` can read it. The daemon finds the changes and reads the first
    4 MiB of the patch before it sends the status, so an error in that
    part comes as a normal error answer. When a larger patch fails after
    its first 4 MiB, the daemon breaks the connection. Do not use a
    patch that you could not read to the end.

    The body comes from the guest, so it is untrusted data. On a
    terminal, show control characters only in escaped form.

    Args:
        id (str):
        path (list[str] | Unset):
        context (int | Unset):  Default: 3.
        binary (bool | Unset):  Default: False.
        git (bool | Unset):  Default: False.
        ignored (bool | Unset):  Default: False.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | str
    """

    return (
        await asyncio_detailed(
            id=id,
            client=client,
            path=path,
            context=context,
            binary=binary,
            git=git,
            ignored=ignored,
        )
    ).parsed
