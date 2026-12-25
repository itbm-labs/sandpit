from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...models.sandbox_branch import SandboxBranch
from ...models.task_pick import TaskPick
from ...types import UNSET, Response, Unset


def _get_kwargs(
    task: str,
    attempt: int,
    *,
    body: TaskPick,
    idempotency_key: str | Unset = UNSET,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/tasks/{task}/attempts/{attempt}/pick".format(
            task=quote(str(task), safe=""),
            attempt=quote(str(attempt), safe=""),
        ),
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Error | SandboxBranch:
    if response.status_code == 200:
        response_200 = SandboxBranch.from_dict(response.json())

        return response_200

    response_default = Error.from_dict(response.json())

    return response_default


def _build_response(
    *, client: AuthenticatedClient | Client, response: httpx2.Response
) -> Response[Error | SandboxBranch]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    task: str,
    attempt: int,
    *,
    client: AuthenticatedClient | Client,
    body: TaskPick,
    idempotency_key: str | Unset = UNSET,
) -> Response[Error | SandboxBranch]:
    """Make a branch of the host repository from the result of an attempt.

     The rules are the rules of `createSandboxBranch`. The sandbox does
    not have to run, and it can be gone.

    Args:
        task (str):
        attempt (int):
        idempotency_key (str | Unset):
        body (TaskPick):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | SandboxBranch]
    """

    kwargs = _get_kwargs(
        task=task,
        attempt=attempt,
        body=body,
        idempotency_key=idempotency_key,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    task: str,
    attempt: int,
    *,
    client: AuthenticatedClient | Client,
    body: TaskPick,
    idempotency_key: str | Unset = UNSET,
) -> Error | SandboxBranch | None:
    """Make a branch of the host repository from the result of an attempt.

     The rules are the rules of `createSandboxBranch`. The sandbox does
    not have to run, and it can be gone.

    Args:
        task (str):
        attempt (int):
        idempotency_key (str | Unset):
        body (TaskPick):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | SandboxBranch
    """

    return sync_detailed(
        task=task,
        attempt=attempt,
        client=client,
        body=body,
        idempotency_key=idempotency_key,
    ).parsed


async def asyncio_detailed(
    task: str,
    attempt: int,
    *,
    client: AuthenticatedClient | Client,
    body: TaskPick,
    idempotency_key: str | Unset = UNSET,
) -> Response[Error | SandboxBranch]:
    """Make a branch of the host repository from the result of an attempt.

     The rules are the rules of `createSandboxBranch`. The sandbox does
    not have to run, and it can be gone.

    Args:
        task (str):
        attempt (int):
        idempotency_key (str | Unset):
        body (TaskPick):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | SandboxBranch]
    """

    kwargs = _get_kwargs(
        task=task,
        attempt=attempt,
        body=body,
        idempotency_key=idempotency_key,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    task: str,
    attempt: int,
    *,
    client: AuthenticatedClient | Client,
    body: TaskPick,
    idempotency_key: str | Unset = UNSET,
) -> Error | SandboxBranch | None:
    """Make a branch of the host repository from the result of an attempt.

     The rules are the rules of `createSandboxBranch`. The sandbox does
    not have to run, and it can be gone.

    Args:
        task (str):
        attempt (int):
        idempotency_key (str | Unset):
        body (TaskPick):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | SandboxBranch
    """

    return (
        await asyncio_detailed(
            task=task,
            attempt=attempt,
            client=client,
            body=body,
            idempotency_key=idempotency_key,
        )
    ).parsed
