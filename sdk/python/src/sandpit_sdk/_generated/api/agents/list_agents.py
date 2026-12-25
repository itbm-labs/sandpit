from http import HTTPStatus
from typing import Any

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.agent_info import AgentInfo
from ...models.error import Error
from ...types import Response


def _get_kwargs() -> dict[str, Any]:

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/agents",
    }

    return _kwargs


def _parse_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Error | list[AgentInfo]:
    if response.status_code == 200:
        response_200 = []
        _response_200 = response.json()
        for response_200_item_data in _response_200:
            response_200_item = AgentInfo.from_dict(response_200_item_data)

            response_200.append(response_200_item)

        return response_200

    response_default = Error.from_dict(response.json())

    return response_default


def _build_response(
    *, client: AuthenticatedClient | Client, response: httpx2.Response
) -> Response[Error | list[AgentInfo]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
) -> Response[Error | list[AgentInfo]]:
    """List the agents.

     Lists the agents that `createSandbox` accepts, sorted by name: the
    built-in agents and the agents of the user. An agent of the user
    comes from an agent file (`addAgent`). A file with the name of a
    built-in agent changes that agent.

    The texts of an agent file can come from the internet, so they are
    untrusted. Show them only as escaped text.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | list[AgentInfo]]
    """

    kwargs = _get_kwargs()

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    *,
    client: AuthenticatedClient | Client,
) -> Error | list[AgentInfo] | None:
    """List the agents.

     Lists the agents that `createSandbox` accepts, sorted by name: the
    built-in agents and the agents of the user. An agent of the user
    comes from an agent file (`addAgent`). A file with the name of a
    built-in agent changes that agent.

    The texts of an agent file can come from the internet, so they are
    untrusted. Show them only as escaped text.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | list[AgentInfo]
    """

    return sync_detailed(
        client=client,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
) -> Response[Error | list[AgentInfo]]:
    """List the agents.

     Lists the agents that `createSandbox` accepts, sorted by name: the
    built-in agents and the agents of the user. An agent of the user
    comes from an agent file (`addAgent`). A file with the name of a
    built-in agent changes that agent.

    The texts of an agent file can come from the internet, so they are
    untrusted. Show them only as escaped text.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | list[AgentInfo]]
    """

    kwargs = _get_kwargs()

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
) -> Error | list[AgentInfo] | None:
    """List the agents.

     Lists the agents that `createSandbox` accepts, sorted by name: the
    built-in agents and the agents of the user. An agent of the user
    comes from an agent file (`addAgent`). A file with the name of a
    built-in agent changes that agent.

    The texts of an agent file can come from the internet, so they are
    untrusted. Show them only as escaped text.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | list[AgentInfo]
    """

    return (
        await asyncio_detailed(
            client=client,
        )
    ).parsed
