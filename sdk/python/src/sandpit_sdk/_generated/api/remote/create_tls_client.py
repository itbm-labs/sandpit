from http import HTTPStatus
from typing import Any

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...models.tls_client_bundle import TLSClientBundle
from ...models.tls_client_create import TLSClientCreate
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    body: TLSClientCreate,
    idempotency_key: str | Unset = UNSET,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/system/remote/tls-clients",
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Error | TLSClientBundle:
    if response.status_code == 201:
        response_201 = TLSClientBundle.from_dict(response.json())

        return response_201

    response_default = Error.from_dict(response.json())

    return response_default


def _build_response(
    *, client: AuthenticatedClient | Client, response: httpx2.Response
) -> Response[Error | TLSClientBundle]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: TLSClientCreate,
    idempotency_key: str | Unset = UNSET,
) -> Response[Error | TLSClientBundle]:
    """Make a client certificate and a token for the TLS listener.

     Makes a token, and a client certificate that the Sandpit CA signs.
    The answer has the private key of the certificate and the token
    value. The daemon does not keep them and does not keep the answer
    for a repeated `Idempotency-Key`. When the settings give your own
    client CA, the daemon cannot sign, and the answer is `conflict`.

    Args:
        idempotency_key (str | Unset):
        body (TLSClientCreate):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | TLSClientBundle]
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
    body: TLSClientCreate,
    idempotency_key: str | Unset = UNSET,
) -> Error | TLSClientBundle | None:
    """Make a client certificate and a token for the TLS listener.

     Makes a token, and a client certificate that the Sandpit CA signs.
    The answer has the private key of the certificate and the token
    value. The daemon does not keep them and does not keep the answer
    for a repeated `Idempotency-Key`. When the settings give your own
    client CA, the daemon cannot sign, and the answer is `conflict`.

    Args:
        idempotency_key (str | Unset):
        body (TLSClientCreate):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | TLSClientBundle
    """

    return sync_detailed(
        client=client,
        body=body,
        idempotency_key=idempotency_key,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: TLSClientCreate,
    idempotency_key: str | Unset = UNSET,
) -> Response[Error | TLSClientBundle]:
    """Make a client certificate and a token for the TLS listener.

     Makes a token, and a client certificate that the Sandpit CA signs.
    The answer has the private key of the certificate and the token
    value. The daemon does not keep them and does not keep the answer
    for a repeated `Idempotency-Key`. When the settings give your own
    client CA, the daemon cannot sign, and the answer is `conflict`.

    Args:
        idempotency_key (str | Unset):
        body (TLSClientCreate):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | TLSClientBundle]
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
    body: TLSClientCreate,
    idempotency_key: str | Unset = UNSET,
) -> Error | TLSClientBundle | None:
    """Make a client certificate and a token for the TLS listener.

     Makes a token, and a client certificate that the Sandpit CA signs.
    The answer has the private key of the certificate and the token
    value. The daemon does not keep them and does not keep the answer
    for a repeated `Idempotency-Key`. When the settings give your own
    client CA, the daemon cannot sign, and the answer is `conflict`.

    Args:
        idempotency_key (str | Unset):
        body (TLSClientCreate):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | TLSClientBundle
    """

    return (
        await asyncio_detailed(
            client=client,
            body=body,
            idempotency_key=idempotency_key,
        )
    ).parsed
