from http import HTTPStatus
from typing import Any

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...models.operation import Operation
from ...models.sandbox_create import SandboxCreate
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    body: SandboxCreate,
    idempotency_key: str | Unset = UNSET,
    sandpit_terminal: str | Unset = UNSET,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    if not isinstance(sandpit_terminal, Unset):
        headers["Sandpit-Terminal"] = sandpit_terminal

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/sandboxes",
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
    *,
    client: AuthenticatedClient | Client,
    body: SandboxCreate,
    idempotency_key: str | Unset = UNSET,
    sandpit_terminal: str | Unset = UNSET,
) -> Response[Error | Operation]:
    """Create a sandbox.

     Creates a sandbox and, when `start` is true (the default), starts it.
    The daemon pulls the template first if it is not on the host.

    With `kits`, the daemon pulls the kits, composes them and applies
    their capabilities. When the kits ask for more than their stored
    grant, the daemon asks a `kit` approval. When it cannot ask, the
    create fails with `forbidden` and the reason
    `kit_approval_required`.

    A workspace or a mount that is the home folder of the user, that
    holds it, or that has keys or logins, gives `forbidden` with the
    reason `sensitive_folder`. The message names what an agent can read
    there. Ask the user, then send the request again with
    `allow_sensitive_folders`.

    Some fields need the scope `admin`, also with a `run` token:
    `ssh_agent.enabled`, `allow_sensitive_folders`, `agent_config`, a
    `template` that is not a registry reference, and the host paths of
    `kit_options`. With a `run` token, the
    workspace, the sources of `mounts` and the base of `worktree` must
    be in the roots of the token.

    With `builder`, the answer is the operation of a builder sandbox.
    Only `agent` (`shell`), `template`, `backend`, `resources` and
    `pull` can have a value then. When the operation fails with the
    reason `builder_lost`, send the request again one time.

    Args:
        idempotency_key (str | Unset):
        sandpit_terminal (str | Unset):
        body (SandboxCreate):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | Operation]
    """

    kwargs = _get_kwargs(
        body=body,
        idempotency_key=idempotency_key,
        sandpit_terminal=sandpit_terminal,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    *,
    client: AuthenticatedClient | Client,
    body: SandboxCreate,
    idempotency_key: str | Unset = UNSET,
    sandpit_terminal: str | Unset = UNSET,
) -> Error | Operation | None:
    """Create a sandbox.

     Creates a sandbox and, when `start` is true (the default), starts it.
    The daemon pulls the template first if it is not on the host.

    With `kits`, the daemon pulls the kits, composes them and applies
    their capabilities. When the kits ask for more than their stored
    grant, the daemon asks a `kit` approval. When it cannot ask, the
    create fails with `forbidden` and the reason
    `kit_approval_required`.

    A workspace or a mount that is the home folder of the user, that
    holds it, or that has keys or logins, gives `forbidden` with the
    reason `sensitive_folder`. The message names what an agent can read
    there. Ask the user, then send the request again with
    `allow_sensitive_folders`.

    Some fields need the scope `admin`, also with a `run` token:
    `ssh_agent.enabled`, `allow_sensitive_folders`, `agent_config`, a
    `template` that is not a registry reference, and the host paths of
    `kit_options`. With a `run` token, the
    workspace, the sources of `mounts` and the base of `worktree` must
    be in the roots of the token.

    With `builder`, the answer is the operation of a builder sandbox.
    Only `agent` (`shell`), `template`, `backend`, `resources` and
    `pull` can have a value then. When the operation fails with the
    reason `builder_lost`, send the request again one time.

    Args:
        idempotency_key (str | Unset):
        sandpit_terminal (str | Unset):
        body (SandboxCreate):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | Operation
    """

    return sync_detailed(
        client=client,
        body=body,
        idempotency_key=idempotency_key,
        sandpit_terminal=sandpit_terminal,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: SandboxCreate,
    idempotency_key: str | Unset = UNSET,
    sandpit_terminal: str | Unset = UNSET,
) -> Response[Error | Operation]:
    """Create a sandbox.

     Creates a sandbox and, when `start` is true (the default), starts it.
    The daemon pulls the template first if it is not on the host.

    With `kits`, the daemon pulls the kits, composes them and applies
    their capabilities. When the kits ask for more than their stored
    grant, the daemon asks a `kit` approval. When it cannot ask, the
    create fails with `forbidden` and the reason
    `kit_approval_required`.

    A workspace or a mount that is the home folder of the user, that
    holds it, or that has keys or logins, gives `forbidden` with the
    reason `sensitive_folder`. The message names what an agent can read
    there. Ask the user, then send the request again with
    `allow_sensitive_folders`.

    Some fields need the scope `admin`, also with a `run` token:
    `ssh_agent.enabled`, `allow_sensitive_folders`, `agent_config`, a
    `template` that is not a registry reference, and the host paths of
    `kit_options`. With a `run` token, the
    workspace, the sources of `mounts` and the base of `worktree` must
    be in the roots of the token.

    With `builder`, the answer is the operation of a builder sandbox.
    Only `agent` (`shell`), `template`, `backend`, `resources` and
    `pull` can have a value then. When the operation fails with the
    reason `builder_lost`, send the request again one time.

    Args:
        idempotency_key (str | Unset):
        sandpit_terminal (str | Unset):
        body (SandboxCreate):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | Operation]
    """

    kwargs = _get_kwargs(
        body=body,
        idempotency_key=idempotency_key,
        sandpit_terminal=sandpit_terminal,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    body: SandboxCreate,
    idempotency_key: str | Unset = UNSET,
    sandpit_terminal: str | Unset = UNSET,
) -> Error | Operation | None:
    """Create a sandbox.

     Creates a sandbox and, when `start` is true (the default), starts it.
    The daemon pulls the template first if it is not on the host.

    With `kits`, the daemon pulls the kits, composes them and applies
    their capabilities. When the kits ask for more than their stored
    grant, the daemon asks a `kit` approval. When it cannot ask, the
    create fails with `forbidden` and the reason
    `kit_approval_required`.

    A workspace or a mount that is the home folder of the user, that
    holds it, or that has keys or logins, gives `forbidden` with the
    reason `sensitive_folder`. The message names what an agent can read
    there. Ask the user, then send the request again with
    `allow_sensitive_folders`.

    Some fields need the scope `admin`, also with a `run` token:
    `ssh_agent.enabled`, `allow_sensitive_folders`, `agent_config`, a
    `template` that is not a registry reference, and the host paths of
    `kit_options`. With a `run` token, the
    workspace, the sources of `mounts` and the base of `worktree` must
    be in the roots of the token.

    With `builder`, the answer is the operation of a builder sandbox.
    Only `agent` (`shell`), `template`, `backend`, `resources` and
    `pull` can have a value then. When the operation fails with the
    reason `builder_lost`, send the request again one time.

    Args:
        idempotency_key (str | Unset):
        sandpit_terminal (str | Unset):
        body (SandboxCreate):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | Operation
    """

    return (
        await asyncio_detailed(
            client=client,
            body=body,
            idempotency_key=idempotency_key,
            sandpit_terminal=sandpit_terminal,
        )
    ).parsed
