from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.checkpoint_diff import CheckpointDiff
from ...models.checkpoint_part import CheckpointPart
from ...models.error import Error
from ...types import UNSET, Response, Unset


def _get_kwargs(
    id: str,
    checkpoint: str,
    *,
    to: str | Unset = "current",
    parts: list[CheckpointPart] | Unset = UNSET,
    patch: bool | Unset = False,
) -> dict[str, Any]:

    params: dict[str, Any] = {}

    params["to"] = to

    json_parts: list[str] | Unset = UNSET
    if not isinstance(parts, Unset):
        json_parts = []
        for parts_item_data in parts:
            parts_item = parts_item_data.value
            json_parts.append(parts_item)

    params["parts"] = json_parts

    params["patch"] = patch

    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/sandboxes/{id}/checkpoints/{checkpoint}/diff".format(
            id=quote(str(id), safe=""),
            checkpoint=quote(str(checkpoint), safe=""),
        ),
        "params": params,
    }

    return _kwargs


def _parse_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> CheckpointDiff | Error:
    if response.status_code == 200:
        response_200 = CheckpointDiff.from_dict(response.json())

        return response_200

    response_default = Error.from_dict(response.json())

    return response_default


def _build_response(
    *, client: AuthenticatedClient | Client, response: httpx2.Response
) -> Response[CheckpointDiff | Error]:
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
    to: str | Unset = "current",
    parts: list[CheckpointPart] | Unset = UNSET,
    patch: bool | Unset = False,
) -> Response[CheckpointDiff | Error]:
    """Compare a checkpoint with another state.

     Lists the files that changed between the checkpoint and the state of
    now, or another checkpoint of the sandbox. The answer has no Docker
    data and no shadow folders. For the state of now of a running
    sandbox, the daemon copies a part of its disk first, so the answer
    can take some time.

    The paths and the patch come from the sandbox, so they are untrusted
    data. On a terminal, show control characters only in escaped form.

    Args:
        id (str):
        checkpoint (str):
        to (str | Unset):  Default: 'current'.
        parts (list[CheckpointPart] | Unset):
        patch (bool | Unset):  Default: False.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[CheckpointDiff | Error]
    """

    kwargs = _get_kwargs(
        id=id,
        checkpoint=checkpoint,
        to=to,
        parts=parts,
        patch=patch,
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
    to: str | Unset = "current",
    parts: list[CheckpointPart] | Unset = UNSET,
    patch: bool | Unset = False,
) -> CheckpointDiff | Error | None:
    """Compare a checkpoint with another state.

     Lists the files that changed between the checkpoint and the state of
    now, or another checkpoint of the sandbox. The answer has no Docker
    data and no shadow folders. For the state of now of a running
    sandbox, the daemon copies a part of its disk first, so the answer
    can take some time.

    The paths and the patch come from the sandbox, so they are untrusted
    data. On a terminal, show control characters only in escaped form.

    Args:
        id (str):
        checkpoint (str):
        to (str | Unset):  Default: 'current'.
        parts (list[CheckpointPart] | Unset):
        patch (bool | Unset):  Default: False.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        CheckpointDiff | Error
    """

    return sync_detailed(
        id=id,
        checkpoint=checkpoint,
        client=client,
        to=to,
        parts=parts,
        patch=patch,
    ).parsed


async def asyncio_detailed(
    id: str,
    checkpoint: str,
    *,
    client: AuthenticatedClient | Client,
    to: str | Unset = "current",
    parts: list[CheckpointPart] | Unset = UNSET,
    patch: bool | Unset = False,
) -> Response[CheckpointDiff | Error]:
    """Compare a checkpoint with another state.

     Lists the files that changed between the checkpoint and the state of
    now, or another checkpoint of the sandbox. The answer has no Docker
    data and no shadow folders. For the state of now of a running
    sandbox, the daemon copies a part of its disk first, so the answer
    can take some time.

    The paths and the patch come from the sandbox, so they are untrusted
    data. On a terminal, show control characters only in escaped form.

    Args:
        id (str):
        checkpoint (str):
        to (str | Unset):  Default: 'current'.
        parts (list[CheckpointPart] | Unset):
        patch (bool | Unset):  Default: False.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[CheckpointDiff | Error]
    """

    kwargs = _get_kwargs(
        id=id,
        checkpoint=checkpoint,
        to=to,
        parts=parts,
        patch=patch,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    id: str,
    checkpoint: str,
    *,
    client: AuthenticatedClient | Client,
    to: str | Unset = "current",
    parts: list[CheckpointPart] | Unset = UNSET,
    patch: bool | Unset = False,
) -> CheckpointDiff | Error | None:
    """Compare a checkpoint with another state.

     Lists the files that changed between the checkpoint and the state of
    now, or another checkpoint of the sandbox. The answer has no Docker
    data and no shadow folders. For the state of now of a running
    sandbox, the daemon copies a part of its disk first, so the answer
    can take some time.

    The paths and the patch come from the sandbox, so they are untrusted
    data. On a terminal, show control characters only in escaped form.

    Args:
        id (str):
        checkpoint (str):
        to (str | Unset):  Default: 'current'.
        parts (list[CheckpointPart] | Unset):
        patch (bool | Unset):  Default: False.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        CheckpointDiff | Error
    """

    return (
        await asyncio_detailed(
            id=id,
            checkpoint=checkpoint,
            client=client,
            to=to,
            parts=parts,
            patch=patch,
        )
    ).parsed
