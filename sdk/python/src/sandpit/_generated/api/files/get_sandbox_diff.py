from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...models.review_diff import ReviewDiff
from ...types import UNSET, Response, Unset


def _get_kwargs(
    id: str,
    *,
    path: list[str] | Unset = UNSET,
    stat: bool | Unset = False,
    git: bool | Unset = False,
    ignored: bool | Unset = False,
) -> dict[str, Any]:

    params: dict[str, Any] = {}

    json_path: list[str] | Unset = UNSET
    if not isinstance(path, Unset):
        json_path = path

    params["path"] = json_path

    params["stat"] = stat

    params["git"] = git

    params["ignored"] = ignored

    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/sandboxes/{id}/diff".format(
            id=quote(str(id), safe=""),
        ),
        "params": params,
    }

    return _kwargs


def _parse_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Error | ReviewDiff:
    if response.status_code == 200:
        response_200 = ReviewDiff.from_dict(response.json())

        return response_200

    response_default = Error.from_dict(response.json())

    return response_default


def _build_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Response[Error | ReviewDiff]:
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
    stat: bool | Unset = False,
    git: bool | Unset = False,
    ignored: bool | Unset = False,
) -> Response[Error | ReviewDiff]:
    """List the changes of a sandbox in review mode.

     Compares the upper layer of the review overlay with the host
    workspace now. A sandbox entry that is the same as the host file is
    not a change. The paths, link targets and line counts come from the
    guest, so they are untrusted data. Show them only as escaped text.

    Two kinds of changes are not in `changes`. `git` counts the changes
    in the `.git` folders, which are private to the sandbox. `ignored`
    counts the changes of the paths that `.gitignore` ignores. To get
    them in `changes`, use the parameters `git` and `ignored`, or give
    a `path` that is in a `.git` folder or that is ignored.

    The sandbox must be in `review` mode (else `invalid_argument`).
    A stopped gVisor sandbox works. A stopped microVM sandbox gives
    `conflict`: start it first.

    Args:
        id (str):
        path (list[str] | Unset):
        stat (bool | Unset):  Default: False.
        git (bool | Unset):  Default: False.
        ignored (bool | Unset):  Default: False.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | ReviewDiff]
    """

    kwargs = _get_kwargs(
        id=id,
        path=path,
        stat=stat,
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
    stat: bool | Unset = False,
    git: bool | Unset = False,
    ignored: bool | Unset = False,
) -> Error | ReviewDiff | None:
    """List the changes of a sandbox in review mode.

     Compares the upper layer of the review overlay with the host
    workspace now. A sandbox entry that is the same as the host file is
    not a change. The paths, link targets and line counts come from the
    guest, so they are untrusted data. Show them only as escaped text.

    Two kinds of changes are not in `changes`. `git` counts the changes
    in the `.git` folders, which are private to the sandbox. `ignored`
    counts the changes of the paths that `.gitignore` ignores. To get
    them in `changes`, use the parameters `git` and `ignored`, or give
    a `path` that is in a `.git` folder or that is ignored.

    The sandbox must be in `review` mode (else `invalid_argument`).
    A stopped gVisor sandbox works. A stopped microVM sandbox gives
    `conflict`: start it first.

    Args:
        id (str):
        path (list[str] | Unset):
        stat (bool | Unset):  Default: False.
        git (bool | Unset):  Default: False.
        ignored (bool | Unset):  Default: False.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | ReviewDiff
    """

    return sync_detailed(
        id=id,
        client=client,
        path=path,
        stat=stat,
        git=git,
        ignored=ignored,
    ).parsed


async def asyncio_detailed(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    path: list[str] | Unset = UNSET,
    stat: bool | Unset = False,
    git: bool | Unset = False,
    ignored: bool | Unset = False,
) -> Response[Error | ReviewDiff]:
    """List the changes of a sandbox in review mode.

     Compares the upper layer of the review overlay with the host
    workspace now. A sandbox entry that is the same as the host file is
    not a change. The paths, link targets and line counts come from the
    guest, so they are untrusted data. Show them only as escaped text.

    Two kinds of changes are not in `changes`. `git` counts the changes
    in the `.git` folders, which are private to the sandbox. `ignored`
    counts the changes of the paths that `.gitignore` ignores. To get
    them in `changes`, use the parameters `git` and `ignored`, or give
    a `path` that is in a `.git` folder or that is ignored.

    The sandbox must be in `review` mode (else `invalid_argument`).
    A stopped gVisor sandbox works. A stopped microVM sandbox gives
    `conflict`: start it first.

    Args:
        id (str):
        path (list[str] | Unset):
        stat (bool | Unset):  Default: False.
        git (bool | Unset):  Default: False.
        ignored (bool | Unset):  Default: False.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | ReviewDiff]
    """

    kwargs = _get_kwargs(
        id=id,
        path=path,
        stat=stat,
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
    stat: bool | Unset = False,
    git: bool | Unset = False,
    ignored: bool | Unset = False,
) -> Error | ReviewDiff | None:
    """List the changes of a sandbox in review mode.

     Compares the upper layer of the review overlay with the host
    workspace now. A sandbox entry that is the same as the host file is
    not a change. The paths, link targets and line counts come from the
    guest, so they are untrusted data. Show them only as escaped text.

    Two kinds of changes are not in `changes`. `git` counts the changes
    in the `.git` folders, which are private to the sandbox. `ignored`
    counts the changes of the paths that `.gitignore` ignores. To get
    them in `changes`, use the parameters `git` and `ignored`, or give
    a `path` that is in a `.git` folder or that is ignored.

    The sandbox must be in `review` mode (else `invalid_argument`).
    A stopped gVisor sandbox works. A stopped microVM sandbox gives
    `conflict`: start it first.

    Args:
        id (str):
        path (list[str] | Unset):
        stat (bool | Unset):  Default: False.
        git (bool | Unset):  Default: False.
        ignored (bool | Unset):  Default: False.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | ReviewDiff
    """

    return (
        await asyncio_detailed(
            id=id,
            client=client,
            path=path,
            stat=stat,
            git=git,
            ignored=ignored,
        )
    ).parsed
