from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...models.secret_verification import SecretVerification
from ...types import Response


def _get_kwargs(
    scope: str,
    name: str,
) -> dict[str, Any]:

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/secrets/{scope}/{name}/verify".format(
            scope=quote(str(scope), safe=""),
            name=quote(str(name), safe=""),
        ),
    }

    return _kwargs


def _parse_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Error | SecretVerification:
    if response.status_code == 200:
        response_200 = SecretVerification.from_dict(response.json())

        return response_200

    response_default = Error.from_dict(response.json())

    return response_default


def _build_response(
    *, client: AuthenticatedClient | Client, response: httpx2.Response
) -> Response[Error | SecretVerification]:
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
) -> Response[Error | SecretVerification]:
    """Ask the server of a service if it accepts the secret.

     The daemon sends one request with the stored value to the server of
    the service. The request reads data that costs nothing, for example
    the list of the models. The answer has no value and no data of the
    server.

    Some services have no such request: for them, the answer is
    `not_implemented`. A login (`oauth`) and a custom secret also give
    `not_implemented`.

    Args:
        scope (str):
        name (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | SecretVerification]
    """

    kwargs = _get_kwargs(
        scope=scope,
        name=name,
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
) -> Error | SecretVerification | None:
    """Ask the server of a service if it accepts the secret.

     The daemon sends one request with the stored value to the server of
    the service. The request reads data that costs nothing, for example
    the list of the models. The answer has no value and no data of the
    server.

    Some services have no such request: for them, the answer is
    `not_implemented`. A login (`oauth`) and a custom secret also give
    `not_implemented`.

    Args:
        scope (str):
        name (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | SecretVerification
    """

    return sync_detailed(
        scope=scope,
        name=name,
        client=client,
    ).parsed


async def asyncio_detailed(
    scope: str,
    name: str,
    *,
    client: AuthenticatedClient | Client,
) -> Response[Error | SecretVerification]:
    """Ask the server of a service if it accepts the secret.

     The daemon sends one request with the stored value to the server of
    the service. The request reads data that costs nothing, for example
    the list of the models. The answer has no value and no data of the
    server.

    Some services have no such request: for them, the answer is
    `not_implemented`. A login (`oauth`) and a custom secret also give
    `not_implemented`.

    Args:
        scope (str):
        name (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | SecretVerification]
    """

    kwargs = _get_kwargs(
        scope=scope,
        name=name,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    scope: str,
    name: str,
    *,
    client: AuthenticatedClient | Client,
) -> Error | SecretVerification | None:
    """Ask the server of a service if it accepts the secret.

     The daemon sends one request with the stored value to the server of
    the service. The request reads data that costs nothing, for example
    the list of the models. The answer has no value and no data of the
    server.

    Some services have no such request: for them, the answer is
    `not_implemented`. A login (`oauth`) and a custom secret also give
    `not_implemented`.

    Args:
        scope (str):
        name (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | SecretVerification
    """

    return (
        await asyncio_detailed(
            scope=scope,
            name=name,
            client=client,
        )
    ).parsed
