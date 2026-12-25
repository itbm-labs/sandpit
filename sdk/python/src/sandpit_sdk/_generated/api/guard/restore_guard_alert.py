from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...models.guard_alert import GuardAlert
from ...types import Response


def _get_kwargs(
    id: str,
) -> dict[str, Any]:

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/guard/alerts/{id}/restore".format(
            id=quote(str(id), safe=""),
        ),
    }

    return _kwargs


def _parse_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Error | GuardAlert:
    if response.status_code == 200:
        response_200 = GuardAlert.from_dict(response.json())

        return response_200

    response_default = Error.from_dict(response.json())

    return response_default


def _build_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Response[Error | GuardAlert]:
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
) -> Response[Error | GuardAlert]:
    """Put the copy of an alert back.

     Writes the Git hook or the Git config value that Sandpit removed
    again, and the Git guards then trust it. For a file such as
    `.vscode/tasks.json`, it writes the content of the start of the
    session, or removes a file that was not there.

    When another file is in the place, the daemon keeps it as the copy of
    a closed alert with the action `replaced`. An alert with no copy
    (`restorable` is false) gives `conflict`.

    Args:
        id (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | GuardAlert]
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
) -> Error | GuardAlert | None:
    """Put the copy of an alert back.

     Writes the Git hook or the Git config value that Sandpit removed
    again, and the Git guards then trust it. For a file such as
    `.vscode/tasks.json`, it writes the content of the start of the
    session, or removes a file that was not there.

    When another file is in the place, the daemon keeps it as the copy of
    a closed alert with the action `replaced`. An alert with no copy
    (`restorable` is false) gives `conflict`.

    Args:
        id (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | GuardAlert
    """

    return sync_detailed(
        id=id,
        client=client,
    ).parsed


async def asyncio_detailed(
    id: str,
    *,
    client: AuthenticatedClient | Client,
) -> Response[Error | GuardAlert]:
    """Put the copy of an alert back.

     Writes the Git hook or the Git config value that Sandpit removed
    again, and the Git guards then trust it. For a file such as
    `.vscode/tasks.json`, it writes the content of the start of the
    session, or removes a file that was not there.

    When another file is in the place, the daemon keeps it as the copy of
    a closed alert with the action `replaced`. An alert with no copy
    (`restorable` is false) gives `conflict`.

    Args:
        id (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | GuardAlert]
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
) -> Error | GuardAlert | None:
    """Put the copy of an alert back.

     Writes the Git hook or the Git config value that Sandpit removed
    again, and the Git guards then trust it. For a file such as
    `.vscode/tasks.json`, it writes the content of the start of the
    session, or removes a file that was not there.

    When another file is in the place, the daemon keeps it as the copy of
    a closed alert with the action `replaced`. An alert with no copy
    (`restorable` is false) gives `conflict`.

    Args:
        id (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | GuardAlert
    """

    return (
        await asyncio_detailed(
            id=id,
            client=client,
        )
    ).parsed
