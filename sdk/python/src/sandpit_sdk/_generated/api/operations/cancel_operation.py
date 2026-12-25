from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...models.operation import Operation
from ...types import Response


def _get_kwargs(
    id: str,
) -> dict[str, Any]:

    _kwargs: dict[str, Any] = {
        "method": "delete",
        "url": "/v1/operations/{id}".format(
            id=quote(str(id), safe=""),
        ),
    }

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
    id: str,
    *,
    client: AuthenticatedClient | Client,
) -> Response[Error | Operation]:
    """Cancel a long operation.

     Cancels an operation that has not ended. These kinds can be
    cancelled: `sandbox.create`, `secret.login`, `template.pull`,
    `template.save`, `template.push`, `template.import`,
    `sandbox.import`, `kit.pull`, `mcp.login`, `agent.update`,
    `checkpoint.create`, `checkpoint.restore`, `sandbox.fork` and
    `sandbox.branch`. The
    operation then ends in the state `failed`, with the error code
    `conflict` and the message "the operation was cancelled". An
    operation of another kind, or an operation that has ended, gives
    `conflict`. To cancel a `secret.login`, an `mcp.login` or an
    `agent.update` operation, a token needs the scope `admin`.

    The cancel of a `sandbox.create` removes the new sandbox. When the
    create found a sandbox that exists, the sandbox stays, and only its
    start stops.

    Args:
        id (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | Operation]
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
) -> Error | Operation | None:
    """Cancel a long operation.

     Cancels an operation that has not ended. These kinds can be
    cancelled: `sandbox.create`, `secret.login`, `template.pull`,
    `template.save`, `template.push`, `template.import`,
    `sandbox.import`, `kit.pull`, `mcp.login`, `agent.update`,
    `checkpoint.create`, `checkpoint.restore`, `sandbox.fork` and
    `sandbox.branch`. The
    operation then ends in the state `failed`, with the error code
    `conflict` and the message "the operation was cancelled". An
    operation of another kind, or an operation that has ended, gives
    `conflict`. To cancel a `secret.login`, an `mcp.login` or an
    `agent.update` operation, a token needs the scope `admin`.

    The cancel of a `sandbox.create` removes the new sandbox. When the
    create found a sandbox that exists, the sandbox stays, and only its
    start stops.

    Args:
        id (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | Operation
    """

    return sync_detailed(
        id=id,
        client=client,
    ).parsed


async def asyncio_detailed(
    id: str,
    *,
    client: AuthenticatedClient | Client,
) -> Response[Error | Operation]:
    """Cancel a long operation.

     Cancels an operation that has not ended. These kinds can be
    cancelled: `sandbox.create`, `secret.login`, `template.pull`,
    `template.save`, `template.push`, `template.import`,
    `sandbox.import`, `kit.pull`, `mcp.login`, `agent.update`,
    `checkpoint.create`, `checkpoint.restore`, `sandbox.fork` and
    `sandbox.branch`. The
    operation then ends in the state `failed`, with the error code
    `conflict` and the message "the operation was cancelled". An
    operation of another kind, or an operation that has ended, gives
    `conflict`. To cancel a `secret.login`, an `mcp.login` or an
    `agent.update` operation, a token needs the scope `admin`.

    The cancel of a `sandbox.create` removes the new sandbox. When the
    create found a sandbox that exists, the sandbox stays, and only its
    start stops.

    Args:
        id (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | Operation]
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
) -> Error | Operation | None:
    """Cancel a long operation.

     Cancels an operation that has not ended. These kinds can be
    cancelled: `sandbox.create`, `secret.login`, `template.pull`,
    `template.save`, `template.push`, `template.import`,
    `sandbox.import`, `kit.pull`, `mcp.login`, `agent.update`,
    `checkpoint.create`, `checkpoint.restore`, `sandbox.fork` and
    `sandbox.branch`. The
    operation then ends in the state `failed`, with the error code
    `conflict` and the message "the operation was cancelled". An
    operation of another kind, or an operation that has ended, gives
    `conflict`. To cancel a `secret.login`, an `mcp.login` or an
    `agent.update` operation, a token needs the scope `admin`.

    The cancel of a `sandbox.create` removes the new sandbox. When the
    create found a sandbox that exists, the sandbox stays, and only its
    start stops.

    Args:
        id (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | Operation
    """

    return (
        await asyncio_detailed(
            id=id,
            client=client,
        )
    ).parsed
