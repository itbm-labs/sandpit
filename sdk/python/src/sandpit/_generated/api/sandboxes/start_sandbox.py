from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...models.operation import Operation
from ...types import UNSET, Response, Unset


def _get_kwargs(
    id: str,
    *,
    start_agent: bool | Unset = UNSET,
    idempotency_key: str | Unset = UNSET,
    sandpit_terminal: str | Unset = UNSET,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    if not isinstance(sandpit_terminal, Unset):
        headers["Sandpit-Terminal"] = sandpit_terminal

    params: dict[str, Any] = {}

    params["start_agent"] = start_agent

    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/sandboxes/{id}/start".format(
            id=quote(str(id), safe=""),
        ),
        "params": params,
    }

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
    id: str,
    *,
    client: AuthenticatedClient | Client,
    start_agent: bool | Unset = UNSET,
    idempotency_key: str | Unset = UNSET,
    sandpit_terminal: str | Unset = UNSET,
) -> Response[Error | Operation]:
    """Start a stopped sandbox.

    Args:
        id (str):
        start_agent (bool | Unset):
        idempotency_key (str | Unset):
        sandpit_terminal (str | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | Operation]
    """

    kwargs = _get_kwargs(
        id=id,
        start_agent=start_agent,
        idempotency_key=idempotency_key,
        sandpit_terminal=sandpit_terminal,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    start_agent: bool | Unset = UNSET,
    idempotency_key: str | Unset = UNSET,
    sandpit_terminal: str | Unset = UNSET,
) -> Error | Operation | None:
    """Start a stopped sandbox.

    Args:
        id (str):
        start_agent (bool | Unset):
        idempotency_key (str | Unset):
        sandpit_terminal (str | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | Operation
    """

    return sync_detailed(
        id=id,
        client=client,
        start_agent=start_agent,
        idempotency_key=idempotency_key,
        sandpit_terminal=sandpit_terminal,
    ).parsed


async def asyncio_detailed(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    start_agent: bool | Unset = UNSET,
    idempotency_key: str | Unset = UNSET,
    sandpit_terminal: str | Unset = UNSET,
) -> Response[Error | Operation]:
    """Start a stopped sandbox.

    Args:
        id (str):
        start_agent (bool | Unset):
        idempotency_key (str | Unset):
        sandpit_terminal (str | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | Operation]
    """

    kwargs = _get_kwargs(
        id=id,
        start_agent=start_agent,
        idempotency_key=idempotency_key,
        sandpit_terminal=sandpit_terminal,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    start_agent: bool | Unset = UNSET,
    idempotency_key: str | Unset = UNSET,
    sandpit_terminal: str | Unset = UNSET,
) -> Error | Operation | None:
    """Start a stopped sandbox.

    Args:
        id (str):
        start_agent (bool | Unset):
        idempotency_key (str | Unset):
        sandpit_terminal (str | Unset):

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
            start_agent=start_agent,
            idempotency_key=idempotency_key,
            sandpit_terminal=sandpit_terminal,
        )
    ).parsed
