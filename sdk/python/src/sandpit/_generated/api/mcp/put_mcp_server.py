from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...models.mcp_server import McpServer
from ...models.mcp_server_spec import McpServerSpec
from ...types import UNSET, Response, Unset


def _get_kwargs(
    scope: str,
    name: str,
    *,
    body: McpServerSpec,
    idempotency_key: str | Unset = UNSET,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    _kwargs: dict[str, Any] = {
        "method": "put",
        "url": "/v1/mcp/servers/{scope}/{name}".format(
            scope=quote(str(scope), safe=""),
            name=quote(str(name), safe=""),
        ),
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Error | McpServer:
    if response.status_code == 200:
        response_200 = McpServer.from_dict(response.json())

        return response_200

    response_default = Error.from_dict(response.json())

    return response_default


def _build_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Response[Error | McpServer]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    scope: str,
    name: str,
    *,
    client: AuthenticatedClient | Client,
    body: McpServerSpec,
    idempotency_key: str | Unset = UNSET,
) -> Response[Error | McpServer]:
    """Make or replace an MCP server definition.

     Makes the definition, or replaces it. A definition with the source
    `user` is approved at once. A definition with the source `env` (from
    `sandpit env up`) waits for `approveMcpServer`, unless it replaces an
    approved definition with the same spec. The daemon pulls the `image`
    of a stdio server in the background. A change of `forward` needs a
    new approval.

    Args:
        scope (str):
        name (str):
        idempotency_key (str | Unset):
        body (McpServerSpec): An MCP server definition. A remote server has `url`. A local
            server has `command`, and it runs in a helper sandbox, never on
            the host.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | McpServer]
    """

    kwargs = _get_kwargs(
        scope=scope,
        name=name,
        body=body,
        idempotency_key=idempotency_key,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    scope: str,
    name: str,
    *,
    client: AuthenticatedClient | Client,
    body: McpServerSpec,
    idempotency_key: str | Unset = UNSET,
) -> Error | McpServer | None:
    """Make or replace an MCP server definition.

     Makes the definition, or replaces it. A definition with the source
    `user` is approved at once. A definition with the source `env` (from
    `sandpit env up`) waits for `approveMcpServer`, unless it replaces an
    approved definition with the same spec. The daemon pulls the `image`
    of a stdio server in the background. A change of `forward` needs a
    new approval.

    Args:
        scope (str):
        name (str):
        idempotency_key (str | Unset):
        body (McpServerSpec): An MCP server definition. A remote server has `url`. A local
            server has `command`, and it runs in a helper sandbox, never on
            the host.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | McpServer
    """

    return sync_detailed(
        scope=scope,
        name=name,
        client=client,
        body=body,
        idempotency_key=idempotency_key,
    ).parsed


async def asyncio_detailed(
    scope: str,
    name: str,
    *,
    client: AuthenticatedClient | Client,
    body: McpServerSpec,
    idempotency_key: str | Unset = UNSET,
) -> Response[Error | McpServer]:
    """Make or replace an MCP server definition.

     Makes the definition, or replaces it. A definition with the source
    `user` is approved at once. A definition with the source `env` (from
    `sandpit env up`) waits for `approveMcpServer`, unless it replaces an
    approved definition with the same spec. The daemon pulls the `image`
    of a stdio server in the background. A change of `forward` needs a
    new approval.

    Args:
        scope (str):
        name (str):
        idempotency_key (str | Unset):
        body (McpServerSpec): An MCP server definition. A remote server has `url`. A local
            server has `command`, and it runs in a helper sandbox, never on
            the host.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | McpServer]
    """

    kwargs = _get_kwargs(
        scope=scope,
        name=name,
        body=body,
        idempotency_key=idempotency_key,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    scope: str,
    name: str,
    *,
    client: AuthenticatedClient | Client,
    body: McpServerSpec,
    idempotency_key: str | Unset = UNSET,
) -> Error | McpServer | None:
    """Make or replace an MCP server definition.

     Makes the definition, or replaces it. A definition with the source
    `user` is approved at once. A definition with the source `env` (from
    `sandpit env up`) waits for `approveMcpServer`, unless it replaces an
    approved definition with the same spec. The daemon pulls the `image`
    of a stdio server in the background. A change of `forward` needs a
    new approval.

    Args:
        scope (str):
        name (str):
        idempotency_key (str | Unset):
        body (McpServerSpec): An MCP server definition. A remote server has `url`. A local
            server has `command`, and it runs in a helper sandbox, never on
            the host.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | McpServer
    """

    return (
        await asyncio_detailed(
            scope=scope,
            name=name,
            client=client,
            body=body,
            idempotency_key=idempotency_key,
        )
    ).parsed
