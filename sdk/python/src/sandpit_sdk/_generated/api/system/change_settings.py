from http import HTTPStatus
from typing import Any

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...models.settings_change import SettingsChange
from ...models.settings_change_result import SettingsChangeResult
from ...types import Response


def _get_kwargs(
    *,
    body: SettingsChange,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}

    _kwargs: dict[str, Any] = {
        "method": "patch",
        "url": "/v1/system/settings/keys",
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Error | SettingsChangeResult:
    if response.status_code == 200:
        response_200 = SettingsChangeResult.from_dict(response.json())

        return response_200

    response_default = Error.from_dict(response.json())

    return response_default


def _build_response(
    *, client: AuthenticatedClient | Client, response: httpx2.Response
) -> Response[Error | SettingsChangeResult]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: SettingsChange,
) -> Response[Error | SettingsChangeResult]:
    """Set or remove keys of the settings file.

     Writes all changes to the settings file in one step, and keeps the
    comments and the order of the file. Then the daemon reads its files
    again, as with `reloadDaemon`.

    The daemon checks the new file first. A name that is not a key, or a
    value that the daemon cannot read, gives `invalid_argument`, and the
    file does not change. A change can correct the bad value of a key in
    the file. When the file is not valid YAML, the answer is `conflict`.

    Some keys name a program or a file of the computer of the daemon, or
    open it to other computers (`host_only`). Only a client of that
    computer can change them, through the local socket. Another client
    gets `forbidden` with the reason `host_only`.

    Args:
        body (SettingsChange):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | SettingsChangeResult]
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
    body: SettingsChange,
) -> Error | SettingsChangeResult | None:
    """Set or remove keys of the settings file.

     Writes all changes to the settings file in one step, and keeps the
    comments and the order of the file. Then the daemon reads its files
    again, as with `reloadDaemon`.

    The daemon checks the new file first. A name that is not a key, or a
    value that the daemon cannot read, gives `invalid_argument`, and the
    file does not change. A change can correct the bad value of a key in
    the file. When the file is not valid YAML, the answer is `conflict`.

    Some keys name a program or a file of the computer of the daemon, or
    open it to other computers (`host_only`). Only a client of that
    computer can change them, through the local socket. Another client
    gets `forbidden` with the reason `host_only`.

    Args:
        body (SettingsChange):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | SettingsChangeResult
    """

    return sync_detailed(
        client=client,
        body=body,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: SettingsChange,
) -> Response[Error | SettingsChangeResult]:
    """Set or remove keys of the settings file.

     Writes all changes to the settings file in one step, and keeps the
    comments and the order of the file. Then the daemon reads its files
    again, as with `reloadDaemon`.

    The daemon checks the new file first. A name that is not a key, or a
    value that the daemon cannot read, gives `invalid_argument`, and the
    file does not change. A change can correct the bad value of a key in
    the file. When the file is not valid YAML, the answer is `conflict`.

    Some keys name a program or a file of the computer of the daemon, or
    open it to other computers (`host_only`). Only a client of that
    computer can change them, through the local socket. Another client
    gets `forbidden` with the reason `host_only`.

    Args:
        body (SettingsChange):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | SettingsChangeResult]
    """

    kwargs = _get_kwargs(
        body=body,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    body: SettingsChange,
) -> Error | SettingsChangeResult | None:
    """Set or remove keys of the settings file.

     Writes all changes to the settings file in one step, and keeps the
    comments and the order of the file. Then the daemon reads its files
    again, as with `reloadDaemon`.

    The daemon checks the new file first. A name that is not a key, or a
    value that the daemon cannot read, gives `invalid_argument`, and the
    file does not change. A change can correct the bad value of a key in
    the file. When the file is not valid YAML, the answer is `conflict`.

    Some keys name a program or a file of the computer of the daemon, or
    open it to other computers (`host_only`). Only a client of that
    computer can change them, through the local socket. Another client
    gets `forbidden` with the reason `host_only`.

    Args:
        body (SettingsChange):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | SettingsChangeResult
    """

    return (
        await asyncio_detailed(
            client=client,
            body=body,
        )
    ).parsed
