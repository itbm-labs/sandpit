from http import HTTPStatus
from typing import Any

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.daemon_settings import DaemonSettings
from ...models.daemon_settings_update import DaemonSettingsUpdate
from ...models.error import Error
from ...types import Response


def _get_kwargs(
    *,
    body: DaemonSettingsUpdate,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}

    _kwargs: dict[str, Any] = {
        "method": "put",
        "url": "/v1/system/settings",
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> DaemonSettings | Error:
    if response.status_code == 200:
        response_200 = DaemonSettings.from_dict(response.json())

        return response_200

    response_default = Error.from_dict(response.json())

    return response_default


def _build_response(
    *, client: AuthenticatedClient | Client, response: httpx2.Response
) -> Response[DaemonSettings | Error]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: DaemonSettingsUpdate,
) -> Response[DaemonSettings | Error]:
    """Change the default backend and resources of new sandboxes.

     Writes the changes to the settings file, and keeps its comments. A
    change applies to the sandboxes that you create after it. A field
    that the request does not have does not change.

    An unknown backend, more than 256 CPUs, a memory size below 256 MiB
    or a disk size below 1 GiB gives `invalid_argument`. The value 0
    means the default. When the settings file has an error, the daemon
    does not change it, and the answer is `conflict`.

    Args:
        body (DaemonSettingsUpdate):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[DaemonSettings | Error]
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
    body: DaemonSettingsUpdate,
) -> DaemonSettings | Error | None:
    """Change the default backend and resources of new sandboxes.

     Writes the changes to the settings file, and keeps its comments. A
    change applies to the sandboxes that you create after it. A field
    that the request does not have does not change.

    An unknown backend, more than 256 CPUs, a memory size below 256 MiB
    or a disk size below 1 GiB gives `invalid_argument`. The value 0
    means the default. When the settings file has an error, the daemon
    does not change it, and the answer is `conflict`.

    Args:
        body (DaemonSettingsUpdate):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        DaemonSettings | Error
    """

    return sync_detailed(
        client=client,
        body=body,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: DaemonSettingsUpdate,
) -> Response[DaemonSettings | Error]:
    """Change the default backend and resources of new sandboxes.

     Writes the changes to the settings file, and keeps its comments. A
    change applies to the sandboxes that you create after it. A field
    that the request does not have does not change.

    An unknown backend, more than 256 CPUs, a memory size below 256 MiB
    or a disk size below 1 GiB gives `invalid_argument`. The value 0
    means the default. When the settings file has an error, the daemon
    does not change it, and the answer is `conflict`.

    Args:
        body (DaemonSettingsUpdate):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[DaemonSettings | Error]
    """

    kwargs = _get_kwargs(
        body=body,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    body: DaemonSettingsUpdate,
) -> DaemonSettings | Error | None:
    """Change the default backend and resources of new sandboxes.

     Writes the changes to the settings file, and keeps its comments. A
    change applies to the sandboxes that you create after it. A field
    that the request does not have does not change.

    An unknown backend, more than 256 CPUs, a memory size below 256 MiB
    or a disk size below 1 GiB gives `invalid_argument`. The value 0
    means the default. When the settings file has an error, the daemon
    does not change it, and the answer is `conflict`.

    Args:
        body (DaemonSettingsUpdate):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        DaemonSettings | Error
    """

    return (
        await asyncio_detailed(
            client=client,
            body=body,
        )
    ).parsed
