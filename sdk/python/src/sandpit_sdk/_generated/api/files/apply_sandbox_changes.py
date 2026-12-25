from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...models.review_apply import ReviewApply
from ...models.review_apply_result import ReviewApplyResult
from ...types import UNSET, Response, Unset


def _get_kwargs(
    id: str,
    *,
    body: ReviewApply,
    idempotency_key: str | Unset = UNSET,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/sandboxes/{id}/apply".format(
            id=quote(str(id), safe=""),
        ),
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Error | ReviewApplyResult:
    if response.status_code == 200:
        response_200 = ReviewApplyResult.from_dict(response.json())

        return response_200

    response_default = Error.from_dict(response.json())

    return response_default


def _build_response(
    *, client: AuthenticatedClient | Client, response: httpx2.Response
) -> Response[Error | ReviewApplyResult]:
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
    body: ReviewApply,
    idempotency_key: str | Unset = UNSET,
) -> Response[Error | ReviewApplyResult]:
    """Copy the changes of a sandbox in review mode to the host.

     Copies the selected changes from the sandbox to the host workspace,
    or discards them (`discard`). The daemon first checks each change.
    It never applies a refused change, for example a symbolic link that
    points out of the workspace, or a path in `.git`. It leaves out the
    changes in `.git` folders and of ignored paths, as `GET
    /v1/sandboxes/{id}/diff` does. When a change is
    in conflict with the host, the daemon writes nothing, unless
    `overwrite`, `merge` or `skip_conflicts` is true.

    The answer is 200 also when changes are refused or in conflict. The
    status of each item tells the result. The largest request body is
    8 MiB.

    Args:
        id (str):
        idempotency_key (str | Unset):
        body (ReviewApply):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | ReviewApplyResult]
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
    body: ReviewApply,
    idempotency_key: str | Unset = UNSET,
) -> Error | ReviewApplyResult | None:
    """Copy the changes of a sandbox in review mode to the host.

     Copies the selected changes from the sandbox to the host workspace,
    or discards them (`discard`). The daemon first checks each change.
    It never applies a refused change, for example a symbolic link that
    points out of the workspace, or a path in `.git`. It leaves out the
    changes in `.git` folders and of ignored paths, as `GET
    /v1/sandboxes/{id}/diff` does. When a change is
    in conflict with the host, the daemon writes nothing, unless
    `overwrite`, `merge` or `skip_conflicts` is true.

    The answer is 200 also when changes are refused or in conflict. The
    status of each item tells the result. The largest request body is
    8 MiB.

    Args:
        id (str):
        idempotency_key (str | Unset):
        body (ReviewApply):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | ReviewApplyResult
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
    body: ReviewApply,
    idempotency_key: str | Unset = UNSET,
) -> Response[Error | ReviewApplyResult]:
    """Copy the changes of a sandbox in review mode to the host.

     Copies the selected changes from the sandbox to the host workspace,
    or discards them (`discard`). The daemon first checks each change.
    It never applies a refused change, for example a symbolic link that
    points out of the workspace, or a path in `.git`. It leaves out the
    changes in `.git` folders and of ignored paths, as `GET
    /v1/sandboxes/{id}/diff` does. When a change is
    in conflict with the host, the daemon writes nothing, unless
    `overwrite`, `merge` or `skip_conflicts` is true.

    The answer is 200 also when changes are refused or in conflict. The
    status of each item tells the result. The largest request body is
    8 MiB.

    Args:
        id (str):
        idempotency_key (str | Unset):
        body (ReviewApply):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | ReviewApplyResult]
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
    body: ReviewApply,
    idempotency_key: str | Unset = UNSET,
) -> Error | ReviewApplyResult | None:
    """Copy the changes of a sandbox in review mode to the host.

     Copies the selected changes from the sandbox to the host workspace,
    or discards them (`discard`). The daemon first checks each change.
    It never applies a refused change, for example a symbolic link that
    points out of the workspace, or a path in `.git`. It leaves out the
    changes in `.git` folders and of ignored paths, as `GET
    /v1/sandboxes/{id}/diff` does. When a change is
    in conflict with the host, the daemon writes nothing, unless
    `overwrite`, `merge` or `skip_conflicts` is true.

    The answer is 200 also when changes are refused or in conflict. The
    status of each item tells the result. The largest request body is
    8 MiB.

    Args:
        id (str):
        idempotency_key (str | Unset):
        body (ReviewApply):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | ReviewApplyResult
    """

    return (
        await asyncio_detailed(
            id=id,
            client=client,
            body=body,
            idempotency_key=idempotency_key,
        )
    ).parsed
