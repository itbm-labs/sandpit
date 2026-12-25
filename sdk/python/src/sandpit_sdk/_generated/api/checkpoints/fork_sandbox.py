from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...models.operation import Operation
from ...models.sandbox_fork import SandboxFork
from ...types import UNSET, Response, Unset


def _get_kwargs(
    id: str,
    *,
    body: SandboxFork,
    idempotency_key: str | Unset = UNSET,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/sandboxes/{id}/fork".format(
            id=quote(str(id), safe=""),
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
    id: str,
    *,
    client: AuthenticatedClient | Client,
    body: SandboxFork,
    idempotency_key: str | Unset = UNSET,
) -> Response[Error | Operation]:
    """Make a new sandbox from the state of a sandbox.

     Makes a new sandbox with a copy of the disk of this sandbox, or of
    one of its checkpoints, and with its settings: the agent, the mode,
    the backend, the limits, the mounts, the environment, the kits and
    the policy rules. This sandbox does not change, and it can run on.

    In `direct` and `review` mode, the fork uses the same host folder as
    this sandbox. To give the fork its own files, set `worktree` or
    `workspace`. The fork does not get the published ports, the kit
    volumes, and the secrets and the MCP servers of the scope of this
    sandbox. The `warnings` of the new sandbox name them.

    The operation has the kind `sandbox.fork`, and it can be cancelled.

    Args:
        id (str):
        idempotency_key (str | Unset):
        body (SandboxFork):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | Operation]
    """

    kwargs = _get_kwargs(
        id=id,
        body=body,
        idempotency_key=idempotency_key,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    body: SandboxFork,
    idempotency_key: str | Unset = UNSET,
) -> Error | Operation | None:
    """Make a new sandbox from the state of a sandbox.

     Makes a new sandbox with a copy of the disk of this sandbox, or of
    one of its checkpoints, and with its settings: the agent, the mode,
    the backend, the limits, the mounts, the environment, the kits and
    the policy rules. This sandbox does not change, and it can run on.

    In `direct` and `review` mode, the fork uses the same host folder as
    this sandbox. To give the fork its own files, set `worktree` or
    `workspace`. The fork does not get the published ports, the kit
    volumes, and the secrets and the MCP servers of the scope of this
    sandbox. The `warnings` of the new sandbox name them.

    The operation has the kind `sandbox.fork`, and it can be cancelled.

    Args:
        id (str):
        idempotency_key (str | Unset):
        body (SandboxFork):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | Operation
    """

    return sync_detailed(
        id=id,
        client=client,
        body=body,
        idempotency_key=idempotency_key,
    ).parsed


async def asyncio_detailed(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    body: SandboxFork,
    idempotency_key: str | Unset = UNSET,
) -> Response[Error | Operation]:
    """Make a new sandbox from the state of a sandbox.

     Makes a new sandbox with a copy of the disk of this sandbox, or of
    one of its checkpoints, and with its settings: the agent, the mode,
    the backend, the limits, the mounts, the environment, the kits and
    the policy rules. This sandbox does not change, and it can run on.

    In `direct` and `review` mode, the fork uses the same host folder as
    this sandbox. To give the fork its own files, set `worktree` or
    `workspace`. The fork does not get the published ports, the kit
    volumes, and the secrets and the MCP servers of the scope of this
    sandbox. The `warnings` of the new sandbox name them.

    The operation has the kind `sandbox.fork`, and it can be cancelled.

    Args:
        id (str):
        idempotency_key (str | Unset):
        body (SandboxFork):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | Operation]
    """

    kwargs = _get_kwargs(
        id=id,
        body=body,
        idempotency_key=idempotency_key,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    body: SandboxFork,
    idempotency_key: str | Unset = UNSET,
) -> Error | Operation | None:
    """Make a new sandbox from the state of a sandbox.

     Makes a new sandbox with a copy of the disk of this sandbox, or of
    one of its checkpoints, and with its settings: the agent, the mode,
    the backend, the limits, the mounts, the environment, the kits and
    the policy rules. This sandbox does not change, and it can run on.

    In `direct` and `review` mode, the fork uses the same host folder as
    this sandbox. To give the fork its own files, set `worktree` or
    `workspace`. The fork does not get the published ports, the kit
    volumes, and the secrets and the MCP servers of the scope of this
    sandbox. The `warnings` of the new sandbox name them.

    The operation has the kind `sandbox.fork`, and it can be cancelled.

    Args:
        id (str):
        idempotency_key (str | Unset):
        body (SandboxFork):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | Operation
    """

    return (
        await asyncio_detailed(
            id=id,
            client=client,
            body=body,
            idempotency_key=idempotency_key,
        )
    ).parsed
