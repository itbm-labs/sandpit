from http import HTTPStatus
from typing import Any

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...models.kit_inspect_request import KitInspectRequest
from ...models.kit_inspection import KitInspection
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    body: KitInspectRequest,
    idempotency_key: str | Unset = UNSET,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/kits/inspect",
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Error | KitInspection:
    if response.status_code == 200:
        response_200 = KitInspection.from_dict(response.json())

        return response_200

    response_default = Error.from_dict(response.json())

    return response_default


def _build_response(
    *, client: AuthenticatedClient | Client, response: httpx2.Response
) -> Response[Error | KitInspection]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: KitInspectRequest,
    idempotency_key: str | Unset = UNSET,
) -> Response[Error | KitInspection]:
    """Show the capabilities and the permission surface of kits.

     Composes the kits as a create would, and compares the permission
    surface with the stored grant. It makes no sandbox, and it stores
    no kit and no grant. With the scope `run` or `admin`, the daemon
    reads a kit that is not on the host from its registry, and does
    not keep it. With the scope `read`, a kit that is not on the host
    gives `not_found`. An `oci-layout:` reference needs the scope
    `admin`.

    Args:
        idempotency_key (str | Unset):
        body (KitInspectRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | KitInspection]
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
    body: KitInspectRequest,
    idempotency_key: str | Unset = UNSET,
) -> Error | KitInspection | None:
    """Show the capabilities and the permission surface of kits.

     Composes the kits as a create would, and compares the permission
    surface with the stored grant. It makes no sandbox, and it stores
    no kit and no grant. With the scope `run` or `admin`, the daemon
    reads a kit that is not on the host from its registry, and does
    not keep it. With the scope `read`, a kit that is not on the host
    gives `not_found`. An `oci-layout:` reference needs the scope
    `admin`.

    Args:
        idempotency_key (str | Unset):
        body (KitInspectRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | KitInspection
    """

    return sync_detailed(
        client=client,
        body=body,
        idempotency_key=idempotency_key,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: KitInspectRequest,
    idempotency_key: str | Unset = UNSET,
) -> Response[Error | KitInspection]:
    """Show the capabilities and the permission surface of kits.

     Composes the kits as a create would, and compares the permission
    surface with the stored grant. It makes no sandbox, and it stores
    no kit and no grant. With the scope `run` or `admin`, the daemon
    reads a kit that is not on the host from its registry, and does
    not keep it. With the scope `read`, a kit that is not on the host
    gives `not_found`. An `oci-layout:` reference needs the scope
    `admin`.

    Args:
        idempotency_key (str | Unset):
        body (KitInspectRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | KitInspection]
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
    body: KitInspectRequest,
    idempotency_key: str | Unset = UNSET,
) -> Error | KitInspection | None:
    """Show the capabilities and the permission surface of kits.

     Composes the kits as a create would, and compares the permission
    surface with the stored grant. It makes no sandbox, and it stores
    no kit and no grant. With the scope `run` or `admin`, the daemon
    reads a kit that is not on the host from its registry, and does
    not keep it. With the scope `read`, a kit that is not on the host
    gives `not_found`. An `oci-layout:` reference needs the scope
    `admin`.

    Args:
        idempotency_key (str | Unset):
        body (KitInspectRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | KitInspection
    """

    return (
        await asyncio_detailed(
            client=client,
            body=body,
            idempotency_key=idempotency_key,
        )
    ).parsed
