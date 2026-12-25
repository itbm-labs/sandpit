from http import HTTPStatus
from typing import Any

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...models.settings_list import SettingsList
from ...types import Response


def _get_kwargs() -> dict[str, Any]:

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/system/settings/keys",
    }

    return _kwargs


def _parse_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Error | SettingsList:
    if response.status_code == 200:
        response_200 = SettingsList.from_dict(response.json())

        return response_200

    response_default = Error.from_dict(response.json())

    return response_default


def _build_response(
    *, client: AuthenticatedClient | Client, response: httpx2.Response
) -> Response[Error | SettingsList]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
) -> Response[Error | SettingsList]:
    """List the keys of the settings file with their values.

     Lists each key of the settings file with its value, its default, the
    source of the value, and the time at which a change applies. The
    answer has no password and no token: it hides them in URLs, in keys
    with a name such as `token` and after flags such as `--token`. It
    also hides each argument of a driver plug-in.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | SettingsList]
    """

    kwargs = _get_kwargs()

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    *,
    client: AuthenticatedClient | Client,
) -> Error | SettingsList | None:
    """List the keys of the settings file with their values.

     Lists each key of the settings file with its value, its default, the
    source of the value, and the time at which a change applies. The
    answer has no password and no token: it hides them in URLs, in keys
    with a name such as `token` and after flags such as `--token`. It
    also hides each argument of a driver plug-in.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | SettingsList
    """

    return sync_detailed(
        client=client,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
) -> Response[Error | SettingsList]:
    """List the keys of the settings file with their values.

     Lists each key of the settings file with its value, its default, the
    source of the value, and the time at which a change applies. The
    answer has no password and no token: it hides them in URLs, in keys
    with a name such as `token` and after flags such as `--token`. It
    also hides each argument of a driver plug-in.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | SettingsList]
    """

    kwargs = _get_kwargs()

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
) -> Error | SettingsList | None:
    """List the keys of the settings file with their values.

     Lists each key of the settings file with its value, its default, the
    source of the value, and the time at which a change applies. The
    answer has no password and no token: it hides them in URLs, in keys
    with a name such as `token` and after flags such as `--token`. It
    also hides each argument of a driver plug-in.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | SettingsList
    """

    return (
        await asyncio_detailed(
            client=client,
        )
    ).parsed
