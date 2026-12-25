from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.checkpoint_create import CheckpointCreate
from ...models.error import Error
from ...models.operation import Operation
from ...types import UNSET, Response, Unset


def _get_kwargs(
    id: str,
    *,
    body: CheckpointCreate,
    idempotency_key: str | Unset = UNSET,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/sandboxes/{id}/checkpoints".format(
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
    body: CheckpointCreate,
    idempotency_key: str | Unset = UNSET,
) -> Response[Error | Operation]:
    """Make a checkpoint of a sandbox.

     Copies the state of the sandbox: its disk, and in `direct` and
    `review` mode also the files of the host workspace. A running
    sandbox runs on. It cannot write to its disk for the last step of
    the copy.

    A checkpoint has no memory state and no data of kit volumes. The
    copy of the workspace does not have the files that Git ignores.

    The operation has the kind `checkpoint.create`, and its
    `checkpoint` is the new checkpoint. It can be cancelled.

    Args:
        id (str):
        idempotency_key (str | Unset):
        body (CheckpointCreate):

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
    body: CheckpointCreate,
    idempotency_key: str | Unset = UNSET,
) -> Error | Operation | None:
    """Make a checkpoint of a sandbox.

     Copies the state of the sandbox: its disk, and in `direct` and
    `review` mode also the files of the host workspace. A running
    sandbox runs on. It cannot write to its disk for the last step of
    the copy.

    A checkpoint has no memory state and no data of kit volumes. The
    copy of the workspace does not have the files that Git ignores.

    The operation has the kind `checkpoint.create`, and its
    `checkpoint` is the new checkpoint. It can be cancelled.

    Args:
        id (str):
        idempotency_key (str | Unset):
        body (CheckpointCreate):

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
    body: CheckpointCreate,
    idempotency_key: str | Unset = UNSET,
) -> Response[Error | Operation]:
    """Make a checkpoint of a sandbox.

     Copies the state of the sandbox: its disk, and in `direct` and
    `review` mode also the files of the host workspace. A running
    sandbox runs on. It cannot write to its disk for the last step of
    the copy.

    A checkpoint has no memory state and no data of kit volumes. The
    copy of the workspace does not have the files that Git ignores.

    The operation has the kind `checkpoint.create`, and its
    `checkpoint` is the new checkpoint. It can be cancelled.

    Args:
        id (str):
        idempotency_key (str | Unset):
        body (CheckpointCreate):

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
    body: CheckpointCreate,
    idempotency_key: str | Unset = UNSET,
) -> Error | Operation | None:
    """Make a checkpoint of a sandbox.

     Copies the state of the sandbox: its disk, and in `direct` and
    `review` mode also the files of the host workspace. A running
    sandbox runs on. It cannot write to its disk for the last step of
    the copy.

    A checkpoint has no memory state and no data of kit volumes. The
    copy of the workspace does not have the files that Git ignores.

    The operation has the kind `checkpoint.create`, and its
    `checkpoint` is the new checkpoint. It can be cancelled.

    Args:
        id (str):
        idempotency_key (str | Unset):
        body (CheckpointCreate):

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
