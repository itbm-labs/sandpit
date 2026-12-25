from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...models.exec_ import Exec
from ...models.exec_create import ExecCreate
from ...types import UNSET, Response, Unset


def _get_kwargs(
    id: str,
    *,
    body: ExecCreate,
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
        "url": "/v1/sandboxes/{id}/exec".format(
            id=quote(str(id), safe=""),
        ),
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Error | Exec:
    if response.status_code == 201:
        response_201 = Exec.from_dict(response.json())

        return response_201

    response_default = Error.from_dict(response.json())

    return response_default


def _build_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Response[Error | Exec]:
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
    body: ExecCreate,
    idempotency_key: str | Unset = UNSET,
    sandpit_terminal: str | Unset = UNSET,
) -> Response[Error | Exec]:
    """Create a command session in a sandbox.

     Creates a command session. When `agent` is true, the daemon returns the
    agent session of the sandbox and starts the agent if it does not run.
    A session with `detach: false` starts when the first client attaches.

    `agent_args` and `resume` change how the agent starts. They are for
    one run, and the sandbox does not keep them. When the agent session
    runs already, the answer is `conflict` with the reason
    `agent_running`: attach to the session with no `agent_args` and no
    `resume`, or wait until the agent ends.

    With `prompt` or `headless`, the agent runs as a command of its own
    and not as the agent session: with no terminal, so that the output
    is clean and the exit code is the exit code of the agent.

    Args:
        id (str):
        idempotency_key (str | Unset):
        sandpit_terminal (str | Unset):
        body (ExecCreate):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | Exec]
    """

    kwargs = _get_kwargs(
        id=id,
        body=body,
        idempotency_key=idempotency_key,
        sandpit_terminal=sandpit_terminal,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    body: ExecCreate,
    idempotency_key: str | Unset = UNSET,
    sandpit_terminal: str | Unset = UNSET,
) -> Error | Exec | None:
    """Create a command session in a sandbox.

     Creates a command session. When `agent` is true, the daemon returns the
    agent session of the sandbox and starts the agent if it does not run.
    A session with `detach: false` starts when the first client attaches.

    `agent_args` and `resume` change how the agent starts. They are for
    one run, and the sandbox does not keep them. When the agent session
    runs already, the answer is `conflict` with the reason
    `agent_running`: attach to the session with no `agent_args` and no
    `resume`, or wait until the agent ends.

    With `prompt` or `headless`, the agent runs as a command of its own
    and not as the agent session: with no terminal, so that the output
    is clean and the exit code is the exit code of the agent.

    Args:
        id (str):
        idempotency_key (str | Unset):
        sandpit_terminal (str | Unset):
        body (ExecCreate):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | Exec
    """

    return sync_detailed(
        id=id,
        client=client,
        body=body,
        idempotency_key=idempotency_key,
        sandpit_terminal=sandpit_terminal,
    ).parsed


async def asyncio_detailed(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    body: ExecCreate,
    idempotency_key: str | Unset = UNSET,
    sandpit_terminal: str | Unset = UNSET,
) -> Response[Error | Exec]:
    """Create a command session in a sandbox.

     Creates a command session. When `agent` is true, the daemon returns the
    agent session of the sandbox and starts the agent if it does not run.
    A session with `detach: false` starts when the first client attaches.

    `agent_args` and `resume` change how the agent starts. They are for
    one run, and the sandbox does not keep them. When the agent session
    runs already, the answer is `conflict` with the reason
    `agent_running`: attach to the session with no `agent_args` and no
    `resume`, or wait until the agent ends.

    With `prompt` or `headless`, the agent runs as a command of its own
    and not as the agent session: with no terminal, so that the output
    is clean and the exit code is the exit code of the agent.

    Args:
        id (str):
        idempotency_key (str | Unset):
        sandpit_terminal (str | Unset):
        body (ExecCreate):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | Exec]
    """

    kwargs = _get_kwargs(
        id=id,
        body=body,
        idempotency_key=idempotency_key,
        sandpit_terminal=sandpit_terminal,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    body: ExecCreate,
    idempotency_key: str | Unset = UNSET,
    sandpit_terminal: str | Unset = UNSET,
) -> Error | Exec | None:
    """Create a command session in a sandbox.

     Creates a command session. When `agent` is true, the daemon returns the
    agent session of the sandbox and starts the agent if it does not run.
    A session with `detach: false` starts when the first client attaches.

    `agent_args` and `resume` change how the agent starts. They are for
    one run, and the sandbox does not keep them. When the agent session
    runs already, the answer is `conflict` with the reason
    `agent_running`: attach to the session with no `agent_args` and no
    `resume`, or wait until the agent ends.

    With `prompt` or `headless`, the agent runs as a command of its own
    and not as the agent session: with no terminal, so that the output
    is clean and the exit code is the exit code of the agent.

    Args:
        id (str):
        idempotency_key (str | Unset):
        sandpit_terminal (str | Unset):
        body (ExecCreate):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | Exec
    """

    return (
        await asyncio_detailed(
            id=id,
            client=client,
            body=body,
            idempotency_key=idempotency_key,
            sandpit_terminal=sandpit_terminal,
        )
    ).parsed
