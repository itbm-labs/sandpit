from http import HTTPStatus
from typing import Any

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...models.kit_pull import KitPull
from ...models.operation import Operation
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    body: KitPull,
    idempotency_key: str | Unset = UNSET,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/kits/pull",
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
    *,
    client: AuthenticatedClient | Client,
    body: KitPull,
    idempotency_key: str | Unset = UNSET,
) -> Response[Error | Operation]:
    """Pull a kit image.

     Pulls a kit and keeps it in the template store. The operation has
    the kind `kit.pull`, and it can be cancelled. With a token that has
    the scope `run`, only a registry reference is accepted.

    Args:
        idempotency_key (str | Unset):
        body (KitPull):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | Operation]
    """

    kwargs = _get_kwargs(
        body=body,
        idempotency_key=idempotency_key,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    *,
    client: AuthenticatedClient | Client,
    body: KitPull,
    idempotency_key: str | Unset = UNSET,
) -> Error | Operation | None:
    """Pull a kit image.

     Pulls a kit and keeps it in the template store. The operation has
    the kind `kit.pull`, and it can be cancelled. With a token that has
    the scope `run`, only a registry reference is accepted.

    Args:
        idempotency_key (str | Unset):
        body (KitPull):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | Operation
    """

    return sync_detailed(
        client=client,
        body=body,
        idempotency_key=idempotency_key,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: KitPull,
    idempotency_key: str | Unset = UNSET,
) -> Response[Error | Operation]:
    """Pull a kit image.

     Pulls a kit and keeps it in the template store. The operation has
    the kind `kit.pull`, and it can be cancelled. With a token that has
    the scope `run`, only a registry reference is accepted.

    Args:
        idempotency_key (str | Unset):
        body (KitPull):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | Operation]
    """

    kwargs = _get_kwargs(
        body=body,
        idempotency_key=idempotency_key,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    body: KitPull,
    idempotency_key: str | Unset = UNSET,
) -> Error | Operation | None:
    """Pull a kit image.

     Pulls a kit and keeps it in the template store. The operation has
    the kind `kit.pull`, and it can be cancelled. With a token that has
    the scope `run`, only a registry reference is accepted.

    Args:
        idempotency_key (str | Unset):
        body (KitPull):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | Operation
    """

    return (
        await asyncio_detailed(
            client=client,
            body=body,
            idempotency_key=idempotency_key,
        )
    ).parsed
