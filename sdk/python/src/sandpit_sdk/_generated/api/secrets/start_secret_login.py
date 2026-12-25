from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...models.operation import Operation
from ...models.secret_login_request import SecretLoginRequest
from ...types import UNSET, Response, Unset


def _get_kwargs(
    scope: str,
    name: str,
    *,
    body: SecretLoginRequest,
    idempotency_key: str | Unset = UNSET,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/secrets/{scope}/{name}/login".format(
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
    body: SecretLoginRequest,
    idempotency_key: str | Unset = UNSET,
) -> Response[Error | Operation]:
    """Start an OAuth login on the host for a credential service.

     Starts the OAuth login of a service on the host. The tokens stay on
    the host, in the keychain. The guest gets only placeholders.

    The operation has the kind `secret.login`. Its `login` field tells
    what to do:

    - `browser`: open `login.authorize_url` in a browser on the host.
      The provider sends the browser back to `login.redirect_uri`, a
      loopback address of the daemon.
    - `manual`: open `login.authorize_url` in any browser, then give the
      code that the provider shows with
      `POST /v1/operations/{id}/code`.
    - `device`: open `login.verification_uri` in any browser, and type
      `login.user_code`.

    The operation ends when the login is complete, fails, expires or is
    cancelled. A new login for the same scope and service cancels the
    old one. A service with no OAuth login gives `invalid_argument`.

    Args:
        scope (str):
        name (str):
        idempotency_key (str | Unset):
        body (SecretLoginRequest):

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
    body: SecretLoginRequest,
    idempotency_key: str | Unset = UNSET,
) -> Error | Operation | None:
    """Start an OAuth login on the host for a credential service.

     Starts the OAuth login of a service on the host. The tokens stay on
    the host, in the keychain. The guest gets only placeholders.

    The operation has the kind `secret.login`. Its `login` field tells
    what to do:

    - `browser`: open `login.authorize_url` in a browser on the host.
      The provider sends the browser back to `login.redirect_uri`, a
      loopback address of the daemon.
    - `manual`: open `login.authorize_url` in any browser, then give the
      code that the provider shows with
      `POST /v1/operations/{id}/code`.
    - `device`: open `login.verification_uri` in any browser, and type
      `login.user_code`.

    The operation ends when the login is complete, fails, expires or is
    cancelled. A new login for the same scope and service cancels the
    old one. A service with no OAuth login gives `invalid_argument`.

    Args:
        scope (str):
        name (str):
        idempotency_key (str | Unset):
        body (SecretLoginRequest):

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
    body: SecretLoginRequest,
    idempotency_key: str | Unset = UNSET,
) -> Response[Error | Operation]:
    """Start an OAuth login on the host for a credential service.

     Starts the OAuth login of a service on the host. The tokens stay on
    the host, in the keychain. The guest gets only placeholders.

    The operation has the kind `secret.login`. Its `login` field tells
    what to do:

    - `browser`: open `login.authorize_url` in a browser on the host.
      The provider sends the browser back to `login.redirect_uri`, a
      loopback address of the daemon.
    - `manual`: open `login.authorize_url` in any browser, then give the
      code that the provider shows with
      `POST /v1/operations/{id}/code`.
    - `device`: open `login.verification_uri` in any browser, and type
      `login.user_code`.

    The operation ends when the login is complete, fails, expires or is
    cancelled. A new login for the same scope and service cancels the
    old one. A service with no OAuth login gives `invalid_argument`.

    Args:
        scope (str):
        name (str):
        idempotency_key (str | Unset):
        body (SecretLoginRequest):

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
    body: SecretLoginRequest,
    idempotency_key: str | Unset = UNSET,
) -> Error | Operation | None:
    """Start an OAuth login on the host for a credential service.

     Starts the OAuth login of a service on the host. The tokens stay on
    the host, in the keychain. The guest gets only placeholders.

    The operation has the kind `secret.login`. Its `login` field tells
    what to do:

    - `browser`: open `login.authorize_url` in a browser on the host.
      The provider sends the browser back to `login.redirect_uri`, a
      loopback address of the daemon.
    - `manual`: open `login.authorize_url` in any browser, then give the
      code that the provider shows with
      `POST /v1/operations/{id}/code`.
    - `device`: open `login.verification_uri` in any browser, and type
      `login.user_code`.

    The operation ends when the login is complete, fails, expires or is
    cancelled. A new login for the same scope and service cancels the
    old one. A service with no OAuth login gives `invalid_argument`.

    Args:
        scope (str):
        name (str):
        idempotency_key (str | Unset):
        body (SecretLoginRequest):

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
