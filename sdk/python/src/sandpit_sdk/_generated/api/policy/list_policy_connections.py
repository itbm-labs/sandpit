from http import HTTPStatus
from typing import Any

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...models.network_connection import NetworkConnection
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    sandbox: str | Unset = UNSET,
) -> dict[str, Any]:

    params: dict[str, Any] = {}

    params["sandbox"] = sandbox

    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/policy/connections",
        "params": params,
    }

    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx2.Response
) -> Error | list[NetworkConnection]:
    if response.status_code == 200:
        response_200 = []
        _response_200 = response.json()
        for response_200_item_data in _response_200:
            response_200_item = NetworkConnection.from_dict(response_200_item_data)

            response_200.append(response_200_item)

        return response_200

    response_default = Error.from_dict(response.json())

    return response_default


def _build_response(
    *, client: AuthenticatedClient | Client, response: httpx2.Response
) -> Response[Error | list[NetworkConnection]]:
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
) -> Response[Error | list[NetworkConnection]]:
    """List the open connections of the sandboxes, oldest first.

     The policy log has an allowed connection only after its end. This
    list has the connections and the HTTP requests that the gateway
    allowed and that did not end yet. For a TLS connection that the
    gateway decrypts, it has the connection and each request that runs.
    It does not have the connections of `host-port@1` and of published
    ports. For each sandbox, it has at most 1000 connections, the oldest
    ones.

    Args:
        sandbox (str | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | list[NetworkConnection]]
    """

    kwargs = _get_kwargs(
        sandbox=sandbox,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    *,
    client: AuthenticatedClient | Client,
    sandbox: str | Unset = UNSET,
) -> Error | list[NetworkConnection] | None:
    """List the open connections of the sandboxes, oldest first.

     The policy log has an allowed connection only after its end. This
    list has the connections and the HTTP requests that the gateway
    allowed and that did not end yet. For a TLS connection that the
    gateway decrypts, it has the connection and each request that runs.
    It does not have the connections of `host-port@1` and of published
    ports. For each sandbox, it has at most 1000 connections, the oldest
    ones.

    Args:
        sandbox (str | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | list[NetworkConnection]
    """

    return sync_detailed(
        client=client,
        sandbox=sandbox,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    sandbox: str | Unset = UNSET,
) -> Response[Error | list[NetworkConnection]]:
    """List the open connections of the sandboxes, oldest first.

     The policy log has an allowed connection only after its end. This
    list has the connections and the HTTP requests that the gateway
    allowed and that did not end yet. For a TLS connection that the
    gateway decrypts, it has the connection and each request that runs.
    It does not have the connections of `host-port@1` and of published
    ports. For each sandbox, it has at most 1000 connections, the oldest
    ones.

    Args:
        sandbox (str | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | list[NetworkConnection]]
    """

    kwargs = _get_kwargs(
        sandbox=sandbox,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    sandbox: str | Unset = UNSET,
) -> Error | list[NetworkConnection] | None:
    """List the open connections of the sandboxes, oldest first.

     The policy log has an allowed connection only after its end. This
    list has the connections and the HTTP requests that the gateway
    allowed and that did not end yet. For a TLS connection that the
    gateway decrypts, it has the connection and each request that runs.
    It does not have the connections of `host-port@1` and of published
    ports. For each sandbox, it has at most 1000 connections, the oldest
    ones.

    Args:
        sandbox (str | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | list[NetworkConnection]
    """

    return (
        await asyncio_detailed(
            client=client,
            sandbox=sandbox,
        )
    ).parsed
