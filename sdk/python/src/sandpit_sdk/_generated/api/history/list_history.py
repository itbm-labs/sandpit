from http import HTTPStatus
from typing import Any

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...models.history_list import HistoryList
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    workspace: str | Unset = UNSET,
    agent: str | Unset = UNSET,
    sandbox: str | Unset = UNSET,
) -> dict[str, Any]:

    params: dict[str, Any] = {}

    params["workspace"] = workspace

    params["agent"] = agent

    params["sandbox"] = sandbox

    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/history",
        "params": params,
    }

    return _kwargs


def _parse_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Error | HistoryList:
    if response.status_code == 200:
        response_200 = HistoryList.from_dict(response.json())

        return response_200

    response_default = Error.from_dict(response.json())

    return response_default


def _build_response(
    *, client: AuthenticatedClient | Client, response: httpx2.Response
) -> Response[Error | HistoryList]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    workspace: str | Unset = UNSET,
    agent: str | Unset = UNSET,
    sandbox: str | Unset = UNSET,
) -> Response[Error | HistoryList]:
    """List the conversations of the agents that the daemon keeps.

     The daemon copies the conversations of an agent to the host before
    a sandbox stops and before a forced remove. The list has the last
    conversation first. The titles come from the sandboxes, so they are
    untrusted text. A title can have the text of the user, so this
    needs the scope `run`.

    Args:
        workspace (str | Unset):
        agent (str | Unset):
        sandbox (str | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | HistoryList]
    """

    kwargs = _get_kwargs(
        workspace=workspace,
        agent=agent,
        sandbox=sandbox,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    *,
    client: AuthenticatedClient | Client,
    workspace: str | Unset = UNSET,
    agent: str | Unset = UNSET,
    sandbox: str | Unset = UNSET,
) -> Error | HistoryList | None:
    """List the conversations of the agents that the daemon keeps.

     The daemon copies the conversations of an agent to the host before
    a sandbox stops and before a forced remove. The list has the last
    conversation first. The titles come from the sandboxes, so they are
    untrusted text. A title can have the text of the user, so this
    needs the scope `run`.

    Args:
        workspace (str | Unset):
        agent (str | Unset):
        sandbox (str | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | HistoryList
    """

    return sync_detailed(
        client=client,
        workspace=workspace,
        agent=agent,
        sandbox=sandbox,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    workspace: str | Unset = UNSET,
    agent: str | Unset = UNSET,
    sandbox: str | Unset = UNSET,
) -> Response[Error | HistoryList]:
    """List the conversations of the agents that the daemon keeps.

     The daemon copies the conversations of an agent to the host before
    a sandbox stops and before a forced remove. The list has the last
    conversation first. The titles come from the sandboxes, so they are
    untrusted text. A title can have the text of the user, so this
    needs the scope `run`.

    Args:
        workspace (str | Unset):
        agent (str | Unset):
        sandbox (str | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | HistoryList]
    """

    kwargs = _get_kwargs(
        workspace=workspace,
        agent=agent,
        sandbox=sandbox,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    workspace: str | Unset = UNSET,
    agent: str | Unset = UNSET,
    sandbox: str | Unset = UNSET,
) -> Error | HistoryList | None:
    """List the conversations of the agents that the daemon keeps.

     The daemon copies the conversations of an agent to the host before
    a sandbox stops and before a forced remove. The list has the last
    conversation first. The titles come from the sandboxes, so they are
    untrusted text. A title can have the text of the user, so this
    needs the scope `run`.

    Args:
        workspace (str | Unset):
        agent (str | Unset):
        sandbox (str | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | HistoryList
    """

    return (
        await asyncio_detailed(
            client=client,
            workspace=workspace,
            agent=agent,
            sandbox=sandbox,
        )
    ).parsed
