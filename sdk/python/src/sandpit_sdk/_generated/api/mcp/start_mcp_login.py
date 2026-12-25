from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...models.mcp_login_request import McpLoginRequest
from ...models.operation import Operation
from ...types import UNSET, Response, Unset


def _get_kwargs(
    scope: str,
    name: str,
    *,
    body: McpLoginRequest,
    idempotency_key: str | Unset = UNSET,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/mcp/servers/{scope}/{name}/login".format(
            scope=quote(str(scope), safe=""),
            name=quote(str(name), safe=""),
        ),
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Error | Operation:
    if response.status_code == 202:
        response_202 = Operation.from_dict(response.json())

        return response_202

    response_default = Error.from_dict(response.json())

    return response_default


def _build_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Response[Error | Operation]:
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
    body: McpLoginRequest,
    idempotency_key: str | Unset = UNSET,
) -> Response[Error | Operation]:
    """Start the OAuth login of a remote MCP server on the host.

     Starts the OAuth login of a server with `auth.oauth`. The tokens
    stay on the host, in the keychain. The operation has the kind
    `mcp.login`, and its `login` field tells what to do, as for
    `secret.login`. The daemon never puts a token or a code in a log,
    an event or an error.

    Args:
        scope (str):
        name (str):
        idempotency_key (str | Unset):
        body (McpLoginRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | Operation]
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
    body: McpLoginRequest,
    idempotency_key: str | Unset = UNSET,
) -> Error | Operation | None:
    """Start the OAuth login of a remote MCP server on the host.

     Starts the OAuth login of a server with `auth.oauth`. The tokens
    stay on the host, in the keychain. The operation has the kind
    `mcp.login`, and its `login` field tells what to do, as for
    `secret.login`. The daemon never puts a token or a code in a log,
    an event or an error.

    Args:
        scope (str):
        name (str):
        idempotency_key (str | Unset):
        body (McpLoginRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | Operation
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
    body: McpLoginRequest,
    idempotency_key: str | Unset = UNSET,
) -> Response[Error | Operation]:
    """Start the OAuth login of a remote MCP server on the host.

     Starts the OAuth login of a server with `auth.oauth`. The tokens
    stay on the host, in the keychain. The operation has the kind
    `mcp.login`, and its `login` field tells what to do, as for
    `secret.login`. The daemon never puts a token or a code in a log,
    an event or an error.

    Args:
        scope (str):
        name (str):
        idempotency_key (str | Unset):
        body (McpLoginRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | Operation]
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
    body: McpLoginRequest,
    idempotency_key: str | Unset = UNSET,
) -> Error | Operation | None:
    """Start the OAuth login of a remote MCP server on the host.

     Starts the OAuth login of a server with `auth.oauth`. The tokens
    stay on the host, in the keychain. The operation has the kind
    `mcp.login`, and its `login` field tells what to do, as for
    `secret.login`. The daemon never puts a token or a code in a log,
    an event or an error.

    Args:
        scope (str):
        name (str):
        idempotency_key (str | Unset):
        body (McpLoginRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | Operation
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
