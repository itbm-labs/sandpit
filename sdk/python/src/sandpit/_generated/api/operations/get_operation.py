from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...models.operation import Operation
from ...types import UNSET, Response, Unset


def _get_kwargs(
    id: str,
    *,
    wait: int | Unset = 0,
    revision: int | Unset = UNSET,
) -> dict[str, Any]:

    params: dict[str, Any] = {}

    params["wait"] = wait

    params["revision"] = revision

    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/operations/{id}".format(
            id=quote(str(id), safe=""),
        ),
        "params": params,
    }

    return _kwargs


def _parse_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Error | Operation:
    if response.status_code == 200:
        response_200 = Operation.from_dict(response.json())

        return response_200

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
    wait: int | Unset = 0,
    revision: int | Unset = UNSET,
) -> Response[Error | Operation]:
    """Get a long operation.

     Returns the operation. Below the scope `admin`, the answer has no
    `login`.

    With `wait`, the call waits for a change of the operation. It
    answers when `revision` of the operation is not the value of the
    parameter `revision`, when the operation has ended, or when the time
    is over. To follow an operation, send `wait` and the `revision` of
    the last answer. With no `revision` parameter, the first call
    answers at once. A daemon that does not know `wait` answers at once,
    and its operation has no `revision`: then wait between the calls.

    Args:
        id (str):
        wait (int | Unset):  Default: 0.
        revision (int | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | Operation]
    """

    kwargs = _get_kwargs(
        id=id,
        wait=wait,
        revision=revision,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    wait: int | Unset = 0,
    revision: int | Unset = UNSET,
) -> Error | Operation | None:
    """Get a long operation.

     Returns the operation. Below the scope `admin`, the answer has no
    `login`.

    With `wait`, the call waits for a change of the operation. It
    answers when `revision` of the operation is not the value of the
    parameter `revision`, when the operation has ended, or when the time
    is over. To follow an operation, send `wait` and the `revision` of
    the last answer. With no `revision` parameter, the first call
    answers at once. A daemon that does not know `wait` answers at once,
    and its operation has no `revision`: then wait between the calls.

    Args:
        id (str):
        wait (int | Unset):  Default: 0.
        revision (int | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | Operation
    """

    return sync_detailed(
        id=id,
        client=client,
        wait=wait,
        revision=revision,
    ).parsed


async def asyncio_detailed(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    wait: int | Unset = 0,
    revision: int | Unset = UNSET,
) -> Response[Error | Operation]:
    """Get a long operation.

     Returns the operation. Below the scope `admin`, the answer has no
    `login`.

    With `wait`, the call waits for a change of the operation. It
    answers when `revision` of the operation is not the value of the
    parameter `revision`, when the operation has ended, or when the time
    is over. To follow an operation, send `wait` and the `revision` of
    the last answer. With no `revision` parameter, the first call
    answers at once. A daemon that does not know `wait` answers at once,
    and its operation has no `revision`: then wait between the calls.

    Args:
        id (str):
        wait (int | Unset):  Default: 0.
        revision (int | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | Operation]
    """

    kwargs = _get_kwargs(
        id=id,
        wait=wait,
        revision=revision,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    wait: int | Unset = 0,
    revision: int | Unset = UNSET,
) -> Error | Operation | None:
    """Get a long operation.

     Returns the operation. Below the scope `admin`, the answer has no
    `login`.

    With `wait`, the call waits for a change of the operation. It
    answers when `revision` of the operation is not the value of the
    parameter `revision`, when the operation has ended, or when the time
    is over. To follow an operation, send `wait` and the `revision` of
    the last answer. With no `revision` parameter, the first call
    answers at once. A daemon that does not know `wait` answers at once,
    and its operation has no `revision`: then wait between the calls.

    Args:
        id (str):
        wait (int | Unset):  Default: 0.
        revision (int | Unset):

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
            wait=wait,
            revision=revision,
        )
    ).parsed
