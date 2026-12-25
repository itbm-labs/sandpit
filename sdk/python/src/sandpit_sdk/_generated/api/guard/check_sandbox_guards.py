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
        "url": "/v1/sandboxes/{id}/guard/check".format(
            id=quote(str(id), safe=""),
        ),
    }

    return _kwargs


def _parse_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Error | list[GuardAlert]:
    if response.status_code == 200:
        response_200 = []
        _response_200 = response.json()
        for response_200_item_data in _response_200:
            response_200_item = GuardAlert.from_dict(response_200_item_data)

            response_200.append(response_200_item)

        return response_200

    response_default = Error.from_dict(response.json())

    return response_default


def _build_response(
    *, client: AuthenticatedClient | Client, response: httpx2.Response
) -> Response[Error | list[GuardAlert]]:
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
) -> Response[Error | list[GuardAlert]]:
    """Compare the files that run on the host, and give the new alerts of a sandbox.

     Compares the files of the workspace that run programs on the host with
    the start of the session, for example `.vscode/tasks.json`. The answer
    has the open alerts of the sandbox that no earlier call of this
    operation returned: also those of the Git hooks and of the Git config.
    The command line shows them at the end of an agent session.

    The daemon does the same check when the sandbox stops, so the
    operation also works for a stopped sandbox.

    Args:
        id (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | list[GuardAlert]]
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
) -> Error | list[GuardAlert] | None:
    """Compare the files that run on the host, and give the new alerts of a sandbox.

     Compares the files of the workspace that run programs on the host with
    the start of the session, for example `.vscode/tasks.json`. The answer
    has the open alerts of the sandbox that no earlier call of this
    operation returned: also those of the Git hooks and of the Git config.
    The command line shows them at the end of an agent session.

    The daemon does the same check when the sandbox stops, so the
    operation also works for a stopped sandbox.

    Args:
        id (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | list[GuardAlert]
    """

    return sync_detailed(
        id=id,
        client=client,
    ).parsed


async def asyncio_detailed(
    id: str,
    *,
    client: AuthenticatedClient | Client,
) -> Response[Error | list[GuardAlert]]:
    """Compare the files that run on the host, and give the new alerts of a sandbox.

     Compares the files of the workspace that run programs on the host with
    the start of the session, for example `.vscode/tasks.json`. The answer
    has the open alerts of the sandbox that no earlier call of this
    operation returned: also those of the Git hooks and of the Git config.
    The command line shows them at the end of an agent session.

    The daemon does the same check when the sandbox stops, so the
    operation also works for a stopped sandbox.

    Args:
        id (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | list[GuardAlert]]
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
) -> Error | list[GuardAlert] | None:
    """Compare the files that run on the host, and give the new alerts of a sandbox.

     Compares the files of the workspace that run programs on the host with
    the start of the session, for example `.vscode/tasks.json`. The answer
    has the open alerts of the sandbox that no earlier call of this
    operation returned: also those of the Git hooks and of the Git config.
    The command line shows them at the end of an agent session.

    The daemon does the same check when the sandbox stops, so the
    operation also works for a stopped sandbox.

    Args:
        id (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | list[GuardAlert]
    """

    return (
        await asyncio_detailed(
            id=id,
            client=client,
        )
    ).parsed
