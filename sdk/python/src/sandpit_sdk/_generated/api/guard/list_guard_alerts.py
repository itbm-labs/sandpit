from http import HTTPStatus
from typing import Any

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...models.guard_alert import GuardAlert
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    sandbox: str | Unset = UNSET,
    closed: bool | Unset = False,
) -> dict[str, Any]:

    params: dict[str, Any] = {}

    params["sandbox"] = sandbox

    params["closed"] = closed

    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/guard/alerts",
        "params": params,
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
    *,
    client: AuthenticatedClient | Client,
    sandbox: str | Unset = UNSET,
    closed: bool | Unset = False,
) -> Response[Error | list[GuardAlert]]:
    """List the alerts of the workspace guards.

     The guards tell when a sandbox changes something that can run code on
    the host: a Git hook, a value in the Git config that runs a program,
    or a file such as `.vscode/tasks.json`. For a hook or a value that
    Sandpit removed, the alert has a copy. The alerts with a copy stay
    when you remove the sandbox.

    Args:
        sandbox (str | Unset):
        closed (bool | Unset):  Default: False.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | list[GuardAlert]]
    """

    kwargs = _get_kwargs(
        sandbox=sandbox,
        closed=closed,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    *,
    client: AuthenticatedClient | Client,
    sandbox: str | Unset = UNSET,
    closed: bool | Unset = False,
) -> Error | list[GuardAlert] | None:
    """List the alerts of the workspace guards.

     The guards tell when a sandbox changes something that can run code on
    the host: a Git hook, a value in the Git config that runs a program,
    or a file such as `.vscode/tasks.json`. For a hook or a value that
    Sandpit removed, the alert has a copy. The alerts with a copy stay
    when you remove the sandbox.

    Args:
        sandbox (str | Unset):
        closed (bool | Unset):  Default: False.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | list[GuardAlert]
    """

    return sync_detailed(
        client=client,
        sandbox=sandbox,
        closed=closed,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    sandbox: str | Unset = UNSET,
    closed: bool | Unset = False,
) -> Response[Error | list[GuardAlert]]:
    """List the alerts of the workspace guards.

     The guards tell when a sandbox changes something that can run code on
    the host: a Git hook, a value in the Git config that runs a program,
    or a file such as `.vscode/tasks.json`. For a hook or a value that
    Sandpit removed, the alert has a copy. The alerts with a copy stay
    when you remove the sandbox.

    Args:
        sandbox (str | Unset):
        closed (bool | Unset):  Default: False.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | list[GuardAlert]]
    """

    kwargs = _get_kwargs(
        sandbox=sandbox,
        closed=closed,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    sandbox: str | Unset = UNSET,
    closed: bool | Unset = False,
) -> Error | list[GuardAlert] | None:
    """List the alerts of the workspace guards.

     The guards tell when a sandbox changes something that can run code on
    the host: a Git hook, a value in the Git config that runs a program,
    or a file such as `.vscode/tasks.json`. For a hook or a value that
    Sandpit removed, the alert has a copy. The alerts with a copy stay
    when you remove the sandbox.

    Args:
        sandbox (str | Unset):
        closed (bool | Unset):  Default: False.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | list[GuardAlert]
    """

    return (
        await asyncio_detailed(
            client=client,
            sandbox=sandbox,
            closed=closed,
        )
    ).parsed
