from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...models.sandbox_mcp import SandboxMcp
from ...types import UNSET, Response, Unset


def _get_kwargs(
    id: str,
    *,
    tools: bool | Unset = False,
) -> dict[str, Any]:

    params: dict[str, Any] = {}

    params["tools"] = tools

    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/sandboxes/{id}/mcp".format(
            id=quote(str(id), safe=""),
        ),
        "params": params,
    }

    return _kwargs


def _parse_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Error | SandboxMcp:
    if response.status_code == 200:
        response_200 = SandboxMcp.from_dict(response.json())

        return response_200

    response_default = Error.from_dict(response.json())

    return response_default


def _build_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Response[Error | SandboxMcp]:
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
    tools: bool | Unset = False,
) -> Response[Error | SandboxMcp]:
    """Get the MCP gateway state of a sandbox.

     Returns the MCP servers that the sandbox can use, with their state.
    With `tools`, the daemon also connects to each server and lists its
    tools. The list of tools can take up to 30 seconds. A server that
    does not answer in this time has the state `failed`. Tool names
    and descriptions come from the MCP servers, so they are untrusted.
    Show them only as escaped text.

    Args:
        id (str):
        tools (bool | Unset):  Default: False.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | SandboxMcp]
    """

    kwargs = _get_kwargs(
        id=id,
        tools=tools,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    tools: bool | Unset = False,
) -> Error | SandboxMcp | None:
    """Get the MCP gateway state of a sandbox.

     Returns the MCP servers that the sandbox can use, with their state.
    With `tools`, the daemon also connects to each server and lists its
    tools. The list of tools can take up to 30 seconds. A server that
    does not answer in this time has the state `failed`. Tool names
    and descriptions come from the MCP servers, so they are untrusted.
    Show them only as escaped text.

    Args:
        id (str):
        tools (bool | Unset):  Default: False.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | SandboxMcp
    """

    return sync_detailed(
        id=id,
        client=client,
        tools=tools,
    ).parsed


async def asyncio_detailed(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    tools: bool | Unset = False,
) -> Response[Error | SandboxMcp]:
    """Get the MCP gateway state of a sandbox.

     Returns the MCP servers that the sandbox can use, with their state.
    With `tools`, the daemon also connects to each server and lists its
    tools. The list of tools can take up to 30 seconds. A server that
    does not answer in this time has the state `failed`. Tool names
    and descriptions come from the MCP servers, so they are untrusted.
    Show them only as escaped text.

    Args:
        id (str):
        tools (bool | Unset):  Default: False.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | SandboxMcp]
    """

    kwargs = _get_kwargs(
        id=id,
        tools=tools,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    tools: bool | Unset = False,
) -> Error | SandboxMcp | None:
    """Get the MCP gateway state of a sandbox.

     Returns the MCP servers that the sandbox can use, with their state.
    With `tools`, the daemon also connects to each server and lists its
    tools. The list of tools can take up to 30 seconds. A server that
    does not answer in this time has the state `failed`. Tool names
    and descriptions come from the MCP servers, so they are untrusted.
    Show them only as escaped text.

    Args:
        id (str):
        tools (bool | Unset):  Default: False.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | SandboxMcp
    """

    return (
        await asyncio_detailed(
            id=id,
            client=client,
            tools=tools,
        )
    ).parsed
