from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...types import UNSET, Response, Unset


def _get_kwargs(
    task: str,
    attempt: int,
    *,
    to: int | Unset = UNSET,
) -> dict[str, Any]:

    params: dict[str, Any] = {}

    params["to"] = to

    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/tasks/{task}/attempts/{attempt}/diff".format(
            task=quote(str(task), safe=""),
            attempt=quote(str(attempt), safe=""),
        ),
        "params": params,
    }

    return _kwargs


def _parse_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Error | str:
    if response.status_code == 200:
        response_200 = response.text
        return response_200

    response_default = Error.from_dict(response.json())

    return response_default


def _build_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Response[Error | str]:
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
    to: int | Unset = UNSET,
) -> Response[Error | str]:
    """Get the changes of an attempt as a patch.

     Gives the changes from the base commit of the task to the result of
    the attempt in the format of `git diff --binary`. With `to`, it gives
    the changes from the result of this attempt to the result of another
    one. The patch comes from the sandbox, so it is untrusted data.

    Args:
        task (str):
        attempt (int):
        to (int | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | str]
    """

    kwargs = _get_kwargs(
        task=task,
        attempt=attempt,
        to=to,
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
    to: int | Unset = UNSET,
) -> Error | str | None:
    """Get the changes of an attempt as a patch.

     Gives the changes from the base commit of the task to the result of
    the attempt in the format of `git diff --binary`. With `to`, it gives
    the changes from the result of this attempt to the result of another
    one. The patch comes from the sandbox, so it is untrusted data.

    Args:
        task (str):
        attempt (int):
        to (int | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | str
    """

    return sync_detailed(
        task=task,
        attempt=attempt,
        client=client,
        to=to,
    ).parsed


async def asyncio_detailed(
    task: str,
    attempt: int,
    *,
    client: AuthenticatedClient | Client,
    to: int | Unset = UNSET,
) -> Response[Error | str]:
    """Get the changes of an attempt as a patch.

     Gives the changes from the base commit of the task to the result of
    the attempt in the format of `git diff --binary`. With `to`, it gives
    the changes from the result of this attempt to the result of another
    one. The patch comes from the sandbox, so it is untrusted data.

    Args:
        task (str):
        attempt (int):
        to (int | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | str]
    """

    kwargs = _get_kwargs(
        task=task,
        attempt=attempt,
        to=to,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    task: str,
    attempt: int,
    *,
    client: AuthenticatedClient | Client,
    to: int | Unset = UNSET,
) -> Error | str | None:
    """Get the changes of an attempt as a patch.

     Gives the changes from the base commit of the task to the result of
    the attempt in the format of `git diff --binary`. With `to`, it gives
    the changes from the result of this attempt to the result of another
    one. The patch comes from the sandbox, so it is untrusted data.

    Args:
        task (str):
        attempt (int):
        to (int | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | str
    """

    return (
        await asyncio_detailed(
            task=task,
            attempt=attempt,
            client=client,
            to=to,
        )
    ).parsed
