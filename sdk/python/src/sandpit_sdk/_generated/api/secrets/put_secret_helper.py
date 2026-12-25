from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...models.secret import Secret
from ...models.secret_helper_ref import SecretHelperRef
from ...types import UNSET, Response, Unset


def _get_kwargs(
    scope: str,
    name: str,
    *,
    body: SecretHelperRef,
    idempotency_key: str | Unset = UNSET,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    _kwargs: dict[str, Any] = {
        "method": "put",
        "url": "/v1/secrets/{scope}/{name}/helper".format(
            scope=quote(str(scope), safe=""),
            name=quote(str(name), safe=""),
        ),
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Error | Secret:
    if response.status_code == 200:
        response_200 = Secret.from_dict(response.json())

        return response_200

    response_default = Error.from_dict(response.json())

    return response_default


def _build_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Response[Error | Secret]:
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
    body: SecretHelperRef,
    idempotency_key: str | Unset = UNSET,
) -> Response[Error | Secret]:
    """Get the value of a secret from a credential helper.

     Makes the secret a helper secret: the daemon runs the credential
    helper `sandpit-credential-<helper>` with `key` when it needs the
    value, and keeps the value in memory for `cache_seconds`. A later
    `PUT /v1/secrets/{scope}/{name}` with a value gives `conflict`.
    Remove the secret first.

    The daemon runs the helper one time before it answers. When the
    helper fails, the secret stays a helper secret, and `status` of the
    answer tells the reason.

    Args:
        scope (str):
        name (str):
        idempotency_key (str | Unset):
        body (SecretHelperRef):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | Secret]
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
    body: SecretHelperRef,
    idempotency_key: str | Unset = UNSET,
) -> Error | Secret | None:
    """Get the value of a secret from a credential helper.

     Makes the secret a helper secret: the daemon runs the credential
    helper `sandpit-credential-<helper>` with `key` when it needs the
    value, and keeps the value in memory for `cache_seconds`. A later
    `PUT /v1/secrets/{scope}/{name}` with a value gives `conflict`.
    Remove the secret first.

    The daemon runs the helper one time before it answers. When the
    helper fails, the secret stays a helper secret, and `status` of the
    answer tells the reason.

    Args:
        scope (str):
        name (str):
        idempotency_key (str | Unset):
        body (SecretHelperRef):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | Secret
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
    body: SecretHelperRef,
    idempotency_key: str | Unset = UNSET,
) -> Response[Error | Secret]:
    """Get the value of a secret from a credential helper.

     Makes the secret a helper secret: the daemon runs the credential
    helper `sandpit-credential-<helper>` with `key` when it needs the
    value, and keeps the value in memory for `cache_seconds`. A later
    `PUT /v1/secrets/{scope}/{name}` with a value gives `conflict`.
    Remove the secret first.

    The daemon runs the helper one time before it answers. When the
    helper fails, the secret stays a helper secret, and `status` of the
    answer tells the reason.

    Args:
        scope (str):
        name (str):
        idempotency_key (str | Unset):
        body (SecretHelperRef):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | Secret]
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
    body: SecretHelperRef,
    idempotency_key: str | Unset = UNSET,
) -> Error | Secret | None:
    """Get the value of a secret from a credential helper.

     Makes the secret a helper secret: the daemon runs the credential
    helper `sandpit-credential-<helper>` with `key` when it needs the
    value, and keeps the value in memory for `cache_seconds`. A later
    `PUT /v1/secrets/{scope}/{name}` with a value gives `conflict`.
    Remove the secret first.

    The daemon runs the helper one time before it answers. When the
    helper fails, the secret stays a helper secret, and `status` of the
    answer tells the reason.

    Args:
        scope (str):
        name (str):
        idempotency_key (str | Unset):
        body (SecretHelperRef):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | Secret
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
