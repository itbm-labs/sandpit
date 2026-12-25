from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.checkpoint_restore import CheckpointRestore
from ...models.error import Error
from ...models.operation import Operation
from ...types import UNSET, Response, Unset


def _get_kwargs(
    id: str,
    checkpoint: str,
    *,
    body: CheckpointRestore,
    idempotency_key: str | Unset = UNSET,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/sandboxes/{id}/checkpoints/{checkpoint}/restore".format(
            id=quote(str(id), safe=""),
            checkpoint=quote(str(checkpoint), safe=""),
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
    checkpoint: str,
    *,
    client: AuthenticatedClient | Client,
    body: CheckpointRestore,
    idempotency_key: str | Unset = UNSET,
) -> Response[Error | Operation]:
    """Put the state of a checkpoint back.

     Replaces the state of the sandbox with the state of the checkpoint.
    A restore of the disk stops a running sandbox, and starts it again.
    A restore of the workspace changes the files on the host. It never
    changes a branch, the index or the config of the Git repository, and
    it keeps a file that changes during the restore.

    The daemon first makes a checkpoint of the state of now, with the
    reason `restore`, so that you can go back. The operation has the
    kind `checkpoint.restore`, and its `checkpoint` is that new
    checkpoint. It can be cancelled until it changes the sandbox.

    Args:
        id (str):
        checkpoint (str):
        idempotency_key (str | Unset):
        body (CheckpointRestore):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | Operation]
    """

    kwargs = _get_kwargs(
        id=id,
        checkpoint=checkpoint,
        body=body,
        idempotency_key=idempotency_key,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    id: str,
    checkpoint: str,
    *,
    client: AuthenticatedClient | Client,
    body: CheckpointRestore,
    idempotency_key: str | Unset = UNSET,
) -> Error | Operation | None:
    """Put the state of a checkpoint back.

     Replaces the state of the sandbox with the state of the checkpoint.
    A restore of the disk stops a running sandbox, and starts it again.
    A restore of the workspace changes the files on the host. It never
    changes a branch, the index or the config of the Git repository, and
    it keeps a file that changes during the restore.

    The daemon first makes a checkpoint of the state of now, with the
    reason `restore`, so that you can go back. The operation has the
    kind `checkpoint.restore`, and its `checkpoint` is that new
    checkpoint. It can be cancelled until it changes the sandbox.

    Args:
        id (str):
        checkpoint (str):
        idempotency_key (str | Unset):
        body (CheckpointRestore):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | Operation
    """

    return sync_detailed(
        id=id,
        checkpoint=checkpoint,
        client=client,
        body=body,
        idempotency_key=idempotency_key,
    ).parsed


async def asyncio_detailed(
    id: str,
    checkpoint: str,
    *,
    client: AuthenticatedClient | Client,
    body: CheckpointRestore,
    idempotency_key: str | Unset = UNSET,
) -> Response[Error | Operation]:
    """Put the state of a checkpoint back.

     Replaces the state of the sandbox with the state of the checkpoint.
    A restore of the disk stops a running sandbox, and starts it again.
    A restore of the workspace changes the files on the host. It never
    changes a branch, the index or the config of the Git repository, and
    it keeps a file that changes during the restore.

    The daemon first makes a checkpoint of the state of now, with the
    reason `restore`, so that you can go back. The operation has the
    kind `checkpoint.restore`, and its `checkpoint` is that new
    checkpoint. It can be cancelled until it changes the sandbox.

    Args:
        id (str):
        checkpoint (str):
        idempotency_key (str | Unset):
        body (CheckpointRestore):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | Operation]
    """

    kwargs = _get_kwargs(
        id=id,
        checkpoint=checkpoint,
        body=body,
        idempotency_key=idempotency_key,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    id: str,
    checkpoint: str,
    *,
    client: AuthenticatedClient | Client,
    body: CheckpointRestore,
    idempotency_key: str | Unset = UNSET,
) -> Error | Operation | None:
    """Put the state of a checkpoint back.

     Replaces the state of the sandbox with the state of the checkpoint.
    A restore of the disk stops a running sandbox, and starts it again.
    A restore of the workspace changes the files on the host. It never
    changes a branch, the index or the config of the Git repository, and
    it keeps a file that changes during the restore.

    The daemon first makes a checkpoint of the state of now, with the
    reason `restore`, so that you can go back. The operation has the
    kind `checkpoint.restore`, and its `checkpoint` is that new
    checkpoint. It can be cancelled until it changes the sandbox.

    Args:
        id (str):
        checkpoint (str):
        idempotency_key (str | Unset):
        body (CheckpointRestore):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | Operation
    """

    return (
        await asyncio_detailed(
            id=id,
            checkpoint=checkpoint,
            client=client,
            body=body,
            idempotency_key=idempotency_key,
        )
    ).parsed
