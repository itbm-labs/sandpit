from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...models.sandbox import Sandbox
from ...types import Response


def _get_kwargs(
    id: str,
) -> dict[str, Any]:

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/sandboxes/{id}/clone/check".format(
            id=quote(str(id), safe=""),
        ),
    }

    return _kwargs


def _parse_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Error | Sandbox:
    if response.status_code == 200:
        response_200 = Sandbox.from_dict(response.json())

        return response_200

    response_default = Error.from_dict(response.json())

    return response_default


def _build_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Response[Error | Sandbox]:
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
) -> Response[Error | Sandbox]:
    """Count the commits and the changes of a sandbox in clone mode.

     Counts the commits that only the clone in the sandbox has, and the
    files with changes that are not committed. With the setting
    `clone.auto_fetch`, the daemon first gets the commits into the host
    repository, as the branches `sandpit-<name>/*`. The answer is the
    sandbox, with the numbers in `clone`.

    The daemon does the same check when the sandbox stops, and before a
    remove with `force`. For a stopped sandbox, the answer has the
    numbers of the last check.

    The sandbox must be in `clone` mode (else `invalid_argument`).

    Args:
        id (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | Sandbox]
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
) -> Error | Sandbox | None:
    """Count the commits and the changes of a sandbox in clone mode.

     Counts the commits that only the clone in the sandbox has, and the
    files with changes that are not committed. With the setting
    `clone.auto_fetch`, the daemon first gets the commits into the host
    repository, as the branches `sandpit-<name>/*`. The answer is the
    sandbox, with the numbers in `clone`.

    The daemon does the same check when the sandbox stops, and before a
    remove with `force`. For a stopped sandbox, the answer has the
    numbers of the last check.

    The sandbox must be in `clone` mode (else `invalid_argument`).

    Args:
        id (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | Sandbox
    """

    return sync_detailed(
        id=id,
        client=client,
    ).parsed


async def asyncio_detailed(
    id: str,
    *,
    client: AuthenticatedClient | Client,
) -> Response[Error | Sandbox]:
    """Count the commits and the changes of a sandbox in clone mode.

     Counts the commits that only the clone in the sandbox has, and the
    files with changes that are not committed. With the setting
    `clone.auto_fetch`, the daemon first gets the commits into the host
    repository, as the branches `sandpit-<name>/*`. The answer is the
    sandbox, with the numbers in `clone`.

    The daemon does the same check when the sandbox stops, and before a
    remove with `force`. For a stopped sandbox, the answer has the
    numbers of the last check.

    The sandbox must be in `clone` mode (else `invalid_argument`).

    Args:
        id (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | Sandbox]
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
) -> Error | Sandbox | None:
    """Count the commits and the changes of a sandbox in clone mode.

     Counts the commits that only the clone in the sandbox has, and the
    files with changes that are not committed. With the setting
    `clone.auto_fetch`, the daemon first gets the commits into the host
    repository, as the branches `sandpit-<name>/*`. The answer is the
    sandbox, with the numbers in `clone`.

    The daemon does the same check when the sandbox stops, and before a
    remove with `force`. For a stopped sandbox, the answer has the
    numbers of the last check.

    The sandbox must be in `clone` mode (else `invalid_argument`).

    Args:
        id (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | Sandbox
    """

    return (
        await asyncio_detailed(
            id=id,
            client=client,
        )
    ).parsed
