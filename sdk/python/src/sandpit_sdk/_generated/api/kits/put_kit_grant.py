from http import HTTPStatus
from typing import Any

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...models.kit_grant import KitGrant
from ...models.kit_grant_request import KitGrantRequest
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    body: KitGrantRequest,
    idempotency_key: str | Unset = UNSET,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    _kwargs: dict[str, Any] = {
        "method": "put",
        "url": "/v1/kits/grants",
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Error | KitGrant:
    if response.status_code == 200:
        response_200 = KitGrant.from_dict(response.json())

        return response_200

    response_default = Error.from_dict(response.json())

    return response_default


def _build_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Response[Error | KitGrant]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: KitGrantRequest,
    idempotency_key: str | Unset = UNSET,
) -> Response[Error | KitGrant]:
    """Store a grant for kits.

     Composes the kits and stores a grant for their permission surface,
    as an `always` answer to a `kit` approval does. A later create with
    the same or a narrower surface needs no approval. A grant for the
    same kit identity replaces the old grant.

    Args:
        idempotency_key (str | Unset):
        body (KitGrantRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | KitGrant]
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
    body: KitGrantRequest,
    idempotency_key: str | Unset = UNSET,
) -> Error | KitGrant | None:
    """Store a grant for kits.

     Composes the kits and stores a grant for their permission surface,
    as an `always` answer to a `kit` approval does. A later create with
    the same or a narrower surface needs no approval. A grant for the
    same kit identity replaces the old grant.

    Args:
        idempotency_key (str | Unset):
        body (KitGrantRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | KitGrant
    """

    return sync_detailed(
        client=client,
        body=body,
        idempotency_key=idempotency_key,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: KitGrantRequest,
    idempotency_key: str | Unset = UNSET,
) -> Response[Error | KitGrant]:
    """Store a grant for kits.

     Composes the kits and stores a grant for their permission surface,
    as an `always` answer to a `kit` approval does. A later create with
    the same or a narrower surface needs no approval. A grant for the
    same kit identity replaces the old grant.

    Args:
        idempotency_key (str | Unset):
        body (KitGrantRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | KitGrant]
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
    body: KitGrantRequest,
    idempotency_key: str | Unset = UNSET,
) -> Error | KitGrant | None:
    """Store a grant for kits.

     Composes the kits and stores a grant for their permission surface,
    as an `always` answer to a `kit` approval does. A later create with
    the same or a narrower surface needs no approval. A grant for the
    same kit identity replaces the old grant.

    Args:
        idempotency_key (str | Unset):
        body (KitGrantRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | KitGrant
    """

    return (
        await asyncio_detailed(
            client=client,
            body=body,
            idempotency_key=idempotency_key,
        )
    ).parsed
