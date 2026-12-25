from http import HTTPStatus
from typing import Any

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...models.task import Task
from ...models.task_create import TaskCreate
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    body: TaskCreate,
    idempotency_key: str | Unset = UNSET,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/tasks",
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Error | Task:
    if response.status_code == 201:
        response_201 = Task.from_dict(response.json())

        return response_201

    response_default = Error.from_dict(response.json())

    return response_default


def _build_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Response[Error | Task]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: TaskCreate,
    idempotency_key: str | Unset = UNSET,
) -> Response[Error | Task]:
    """Run a prompt in more than one sandbox.

     Runs the prompt with each agent, `count` times, in the background.
    Each attempt has a sandbox of its own in `clone` or `review` mode, so
    the files on the host do not change. All attempts start from the
    commit that `HEAD` of the repository names now.

    The setting `tasks.parallel` limits the attempts of all tasks that
    run at the same time. The others wait. The daemon keeps the log and
    the result of each attempt until you remove the task.

    Args:
        idempotency_key (str | Unset):
        body (TaskCreate):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | Task]
    """

    kwargs = _get_kwargs(
        body=body,
        idempotency_key=idempotency_key,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    *,
    client: AuthenticatedClient | Client,
    body: TaskCreate,
    idempotency_key: str | Unset = UNSET,
) -> Error | Task | None:
    """Run a prompt in more than one sandbox.

     Runs the prompt with each agent, `count` times, in the background.
    Each attempt has a sandbox of its own in `clone` or `review` mode, so
    the files on the host do not change. All attempts start from the
    commit that `HEAD` of the repository names now.

    The setting `tasks.parallel` limits the attempts of all tasks that
    run at the same time. The others wait. The daemon keeps the log and
    the result of each attempt until you remove the task.

    Args:
        idempotency_key (str | Unset):
        body (TaskCreate):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | Task
    """

    return sync_detailed(
        client=client,
        body=body,
        idempotency_key=idempotency_key,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: TaskCreate,
    idempotency_key: str | Unset = UNSET,
) -> Response[Error | Task]:
    """Run a prompt in more than one sandbox.

     Runs the prompt with each agent, `count` times, in the background.
    Each attempt has a sandbox of its own in `clone` or `review` mode, so
    the files on the host do not change. All attempts start from the
    commit that `HEAD` of the repository names now.

    The setting `tasks.parallel` limits the attempts of all tasks that
    run at the same time. The others wait. The daemon keeps the log and
    the result of each attempt until you remove the task.

    Args:
        idempotency_key (str | Unset):
        body (TaskCreate):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | Task]
    """

    kwargs = _get_kwargs(
        body=body,
        idempotency_key=idempotency_key,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    body: TaskCreate,
    idempotency_key: str | Unset = UNSET,
) -> Error | Task | None:
    """Run a prompt in more than one sandbox.

     Runs the prompt with each agent, `count` times, in the background.
    Each attempt has a sandbox of its own in `clone` or `review` mode, so
    the files on the host do not change. All attempts start from the
    commit that `HEAD` of the repository names now.

    The setting `tasks.parallel` limits the attempts of all tasks that
    run at the same time. The others wait. The daemon keeps the log and
    the result of each attempt until you remove the task.

    Args:
        idempotency_key (str | Unset):
        body (TaskCreate):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | Task
    """

    return (
        await asyncio_detailed(
            client=client,
            body=body,
            idempotency_key=idempotency_key,
        )
    ).parsed
