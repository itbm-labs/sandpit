from http import HTTPStatus
from typing import Any

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...models.log_level_settings import LogLevelSettings
from ...types import Response


def _get_kwargs(
    *,
    body: LogLevelSettings,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}

    _kwargs: dict[str, Any] = {
        "method": "put",
        "url": "/v1/system/log-level",
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Error | LogLevelSettings:
    if response.status_code == 200:
        response_200 = LogLevelSettings.from_dict(response.json())

        return response_200

    response_default = Error.from_dict(response.json())

    return response_default


def _build_response(
    *, client: AuthenticatedClient | Client, response: httpx2.Response
) -> Response[Error | LogLevelSettings]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: LogLevelSettings,
) -> Response[Error | LogLevelSettings]:
    """Change the level of the daemon log.

     The level applies at once, until the daemon stops. The next start uses
    the level of the `-log-level` flag of sandpitd again. The system
    information has the present level.

    Args:
        body (LogLevelSettings):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | LogLevelSettings]
    """

    kwargs = _get_kwargs(
        body=body,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    *,
    client: AuthenticatedClient | Client,
    body: LogLevelSettings,
) -> Error | LogLevelSettings | None:
    """Change the level of the daemon log.

     The level applies at once, until the daemon stops. The next start uses
    the level of the `-log-level` flag of sandpitd again. The system
    information has the present level.

    Args:
        body (LogLevelSettings):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | LogLevelSettings
    """

    return sync_detailed(
        client=client,
        body=body,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: LogLevelSettings,
) -> Response[Error | LogLevelSettings]:
    """Change the level of the daemon log.

     The level applies at once, until the daemon stops. The next start uses
    the level of the `-log-level` flag of sandpitd again. The system
    information has the present level.

    Args:
        body (LogLevelSettings):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | LogLevelSettings]
    """

    kwargs = _get_kwargs(
        body=body,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    body: LogLevelSettings,
) -> Error | LogLevelSettings | None:
    """Change the level of the daemon log.

     The level applies at once, until the daemon stops. The next start uses
    the level of the `-log-level` flag of sandpitd again. The system
    information has the present level.

    Args:
        body (LogLevelSettings):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | LogLevelSettings
    """

    return (
        await asyncio_detailed(
            client=client,
            body=body,
        )
    ).parsed
