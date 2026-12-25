from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...models.operation import Operation
from ...models.sandbox_branch_create import SandboxBranchCreate
from ...types import UNSET, Response, Unset


def _get_kwargs(
    id: str,
    *,
    body: SandboxBranchCreate,
    idempotency_key: str | Unset = UNSET,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/sandboxes/{id}/branch".format(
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
    body: SandboxBranchCreate,
    idempotency_key: str | Unset = UNSET,
) -> Response[Error | Operation]:
    """Make a branch of the host repository from the work of a sandbox.

     Makes a branch with the commits of the sandbox, and with one more
    commit for the files that are not in a commit. In `clone` mode, the
    commits come from the clone. In `review` mode, the commit has the
    changes that wait for a review. In `direct` mode, the branch starts
    from the branch of the work tree.

    No hook and no command of the repository runs. The daemon never
    changes a branch that a work tree has checked out, and it moves a
    branch only forward: else the operation fails with `conflict`.
    Nothing goes to a remote repository.

    The operation has the kind `sandbox.branch`, and its `branch` is the
    result. It can be cancelled. A stopped sandbox in `clone` mode starts
    for the operation, with no agent, and stops again.

    Args:
        id (str):
        idempotency_key (str | Unset):
        body (SandboxBranchCreate):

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
    body: SandboxBranchCreate,
    idempotency_key: str | Unset = UNSET,
) -> Error | Operation | None:
    """Make a branch of the host repository from the work of a sandbox.

     Makes a branch with the commits of the sandbox, and with one more
    commit for the files that are not in a commit. In `clone` mode, the
    commits come from the clone. In `review` mode, the commit has the
    changes that wait for a review. In `direct` mode, the branch starts
    from the branch of the work tree.

    No hook and no command of the repository runs. The daemon never
    changes a branch that a work tree has checked out, and it moves a
    branch only forward: else the operation fails with `conflict`.
    Nothing goes to a remote repository.

    The operation has the kind `sandbox.branch`, and its `branch` is the
    result. It can be cancelled. A stopped sandbox in `clone` mode starts
    for the operation, with no agent, and stops again.

    Args:
        id (str):
        idempotency_key (str | Unset):
        body (SandboxBranchCreate):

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
    body: SandboxBranchCreate,
    idempotency_key: str | Unset = UNSET,
) -> Response[Error | Operation]:
    """Make a branch of the host repository from the work of a sandbox.

     Makes a branch with the commits of the sandbox, and with one more
    commit for the files that are not in a commit. In `clone` mode, the
    commits come from the clone. In `review` mode, the commit has the
    changes that wait for a review. In `direct` mode, the branch starts
    from the branch of the work tree.

    No hook and no command of the repository runs. The daemon never
    changes a branch that a work tree has checked out, and it moves a
    branch only forward: else the operation fails with `conflict`.
    Nothing goes to a remote repository.

    The operation has the kind `sandbox.branch`, and its `branch` is the
    result. It can be cancelled. A stopped sandbox in `clone` mode starts
    for the operation, with no agent, and stops again.

    Args:
        id (str):
        idempotency_key (str | Unset):
        body (SandboxBranchCreate):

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
    body: SandboxBranchCreate,
    idempotency_key: str | Unset = UNSET,
) -> Error | Operation | None:
    """Make a branch of the host repository from the work of a sandbox.

     Makes a branch with the commits of the sandbox, and with one more
    commit for the files that are not in a commit. In `clone` mode, the
    commits come from the clone. In `review` mode, the commit has the
    changes that wait for a review. In `direct` mode, the branch starts
    from the branch of the work tree.

    No hook and no command of the repository runs. The daemon never
    changes a branch that a work tree has checked out, and it moves a
    branch only forward: else the operation fails with `conflict`.
    Nothing goes to a remote repository.

    The operation has the kind `sandbox.branch`, and its `branch` is the
    result. It can be cancelled. A stopped sandbox in `clone` mode starts
    for the operation, with no agent, and stops again.

    Args:
        id (str):
        idempotency_key (str | Unset):
        body (SandboxBranchCreate):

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
