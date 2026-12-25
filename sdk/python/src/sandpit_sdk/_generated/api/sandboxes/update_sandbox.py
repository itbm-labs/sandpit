from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...models.sandbox import Sandbox
from ...models.sandbox_update import SandboxUpdate
from ...types import Response


def _get_kwargs(
    id: str,
    *,
    body: SandboxUpdate,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}

    _kwargs: dict[str, Any] = {
        "method": "patch",
        "url": "/v1/sandboxes/{id}".format(
            id=quote(str(id), safe=""),
        ),
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Error | Sandbox:
    if response.status_code == 200:
        response_200 = Sandbox.from_dict(response.json())

        return response_200

    response_default = Error.from_dict(response.json())

    return response_default


def _build_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Response[Error | Sandbox]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    body: SandboxUpdate,
) -> Response[Error | Sandbox]:
    """Change the settings of a sandbox.

     Changes the settings that are in the body. The other settings stay.

    `restart_policy`, `idle_timeout_seconds` and `auto_remove` apply at
    once. The other settings apply at the next start: a stopped sandbox
    has them at once, and a sandbox that runs shows them in `pending`
    until it stops or starts again. On a backend that measures the disk
    (`gvisor`), a new disk limit also applies at once.

    The disk limit of a microVM sandbox can only grow. A mount or a
    shadow folder of a sandbox with kits cannot change. With a `run`
    token, the sources of `add_mounts` must be in the roots of the
    token.

    Args:
        id (str):
        body (SandboxUpdate): The settings to change. A field that is not set does not change.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | Sandbox]
    """

    kwargs = _get_kwargs(
        id=id,
        body=body,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    body: SandboxUpdate,
) -> Error | Sandbox | None:
    """Change the settings of a sandbox.

     Changes the settings that are in the body. The other settings stay.

    `restart_policy`, `idle_timeout_seconds` and `auto_remove` apply at
    once. The other settings apply at the next start: a stopped sandbox
    has them at once, and a sandbox that runs shows them in `pending`
    until it stops or starts again. On a backend that measures the disk
    (`gvisor`), a new disk limit also applies at once.

    The disk limit of a microVM sandbox can only grow. A mount or a
    shadow folder of a sandbox with kits cannot change. With a `run`
    token, the sources of `add_mounts` must be in the roots of the
    token.

    Args:
        id (str):
        body (SandboxUpdate): The settings to change. A field that is not set does not change.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | Sandbox
    """

    return sync_detailed(
        id=id,
        client=client,
        body=body,
    ).parsed


async def asyncio_detailed(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    body: SandboxUpdate,
) -> Response[Error | Sandbox]:
    """Change the settings of a sandbox.

     Changes the settings that are in the body. The other settings stay.

    `restart_policy`, `idle_timeout_seconds` and `auto_remove` apply at
    once. The other settings apply at the next start: a stopped sandbox
    has them at once, and a sandbox that runs shows them in `pending`
    until it stops or starts again. On a backend that measures the disk
    (`gvisor`), a new disk limit also applies at once.

    The disk limit of a microVM sandbox can only grow. A mount or a
    shadow folder of a sandbox with kits cannot change. With a `run`
    token, the sources of `add_mounts` must be in the roots of the
    token.

    Args:
        id (str):
        body (SandboxUpdate): The settings to change. A field that is not set does not change.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | Sandbox]
    """

    kwargs = _get_kwargs(
        id=id,
        body=body,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    body: SandboxUpdate,
) -> Error | Sandbox | None:
    """Change the settings of a sandbox.

     Changes the settings that are in the body. The other settings stay.

    `restart_policy`, `idle_timeout_seconds` and `auto_remove` apply at
    once. The other settings apply at the next start: a stopped sandbox
    has them at once, and a sandbox that runs shows them in `pending`
    until it stops or starts again. On a backend that measures the disk
    (`gvisor`), a new disk limit also applies at once.

    The disk limit of a microVM sandbox can only grow. A mount or a
    shadow folder of a sandbox with kits cannot change. With a `run`
    token, the sources of `add_mounts` must be in the roots of the
    token.

    Args:
        id (str):
        body (SandboxUpdate): The settings to change. A field that is not set does not change.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | Sandbox
    """

    return (
        await asyncio_detailed(
            id=id,
            client=client,
            body=body,
        )
    ).parsed
