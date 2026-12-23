from http import HTTPStatus
from typing import Any, cast
from urllib.parse import quote

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...models.event_sink_credential import EventSinkCredential
from ...types import UNSET, Response, Unset


def _get_kwargs(
    name: str,
    *,
    body: EventSinkCredential,
    idempotency_key: str | Unset = UNSET,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    _kwargs: dict[str, Any] = {
        "method": "put",
        "url": "/v1/system/sinks/{name}/credential".format(
            name=quote(str(name), safe=""),
        ),
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Any | Error:
    if response.status_code == 204:
        response_204 = cast(Any, None)
        return response_204

    response_default = Error.from_dict(response.json())

    return response_default


def _build_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Response[Any | Error]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    name: str,
    *,
    client: AuthenticatedClient | Client,
    body: EventSinkCredential,
    idempotency_key: str | Unset = UNSET,
) -> Response[Any | Error]:
    """Set the credential headers of an event sink.

     Puts the header values in the keychain. The sink sends them with
    each request. An empty `headers` object removes the credential. No
    endpoint returns the values.

    Args:
        name (str):
        idempotency_key (str | Unset):
        body (EventSinkCredential):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Any | Error]
    """

    kwargs = _get_kwargs(
        name=name,
        body=body,
        idempotency_key=idempotency_key,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    name: str,
    *,
    client: AuthenticatedClient | Client,
    body: EventSinkCredential,
    idempotency_key: str | Unset = UNSET,
) -> Any | Error | None:
    """Set the credential headers of an event sink.

     Puts the header values in the keychain. The sink sends them with
    each request. An empty `headers` object removes the credential. No
    endpoint returns the values.

    Args:
        name (str):
        idempotency_key (str | Unset):
        body (EventSinkCredential):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Any | Error
    """

    return sync_detailed(
        name=name,
        client=client,
        body=body,
        idempotency_key=idempotency_key,
    ).parsed


async def asyncio_detailed(
    name: str,
    *,
    client: AuthenticatedClient | Client,
    body: EventSinkCredential,
    idempotency_key: str | Unset = UNSET,
) -> Response[Any | Error]:
    """Set the credential headers of an event sink.

     Puts the header values in the keychain. The sink sends them with
    each request. An empty `headers` object removes the credential. No
    endpoint returns the values.

    Args:
        name (str):
        idempotency_key (str | Unset):
        body (EventSinkCredential):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Any | Error]
    """

    kwargs = _get_kwargs(
        name=name,
        body=body,
        idempotency_key=idempotency_key,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    name: str,
    *,
    client: AuthenticatedClient | Client,
    body: EventSinkCredential,
    idempotency_key: str | Unset = UNSET,
) -> Any | Error | None:
    """Set the credential headers of an event sink.

     Puts the header values in the keychain. The sink sends them with
    each request. An empty `headers` object removes the credential. No
    endpoint returns the values.

    Args:
        name (str):
        idempotency_key (str | Unset):
        body (EventSinkCredential):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Any | Error
    """

    return (
        await asyncio_detailed(
            name=name,
            client=client,
            body=body,
            idempotency_key=idempotency_key,
        )
    ).parsed
