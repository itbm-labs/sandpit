from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.builder_release import BuilderRelease
from ...models.error import Error
from ...models.operation import Operation
from ...types import Response


def _get_kwargs(
    id: str,
    *,
    body: BuilderRelease,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/sandboxes/{id}/release".format(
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
    body: BuilderRelease,
) -> Response[Error | Operation]:
    """End the lease of a builder sandbox at the end of a build.

     A builder with a build cache stops, and the next build gets it.
    Another builder goes. With `keep`, the builder becomes an ordinary
    sandbox and runs on. You do not have to wait for the end of the
    operation.

    Args:
        id (str):
        body (BuilderRelease):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | Operation]
    """

    kwargs = _get_kwargs(
        id=id,
        body=body,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    body: BuilderRelease,
) -> Error | Operation | None:
    """End the lease of a builder sandbox at the end of a build.

     A builder with a build cache stops, and the next build gets it.
    Another builder goes. With `keep`, the builder becomes an ordinary
    sandbox and runs on. You do not have to wait for the end of the
    operation.

    Args:
        id (str):
        body (BuilderRelease):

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
    ).parsed


async def asyncio_detailed(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    body: BuilderRelease,
) -> Response[Error | Operation]:
    """End the lease of a builder sandbox at the end of a build.

     A builder with a build cache stops, and the next build gets it.
    Another builder goes. With `keep`, the builder becomes an ordinary
    sandbox and runs on. You do not have to wait for the end of the
    operation.

    Args:
        id (str):
        body (BuilderRelease):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | Operation]
    """

    kwargs = _get_kwargs(
        id=id,
        body=body,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    body: BuilderRelease,
) -> Error | Operation | None:
    """End the lease of a builder sandbox at the end of a build.

     A builder with a build cache stops, and the next build gets it.
    Another builder goes. With `keep`, the builder becomes an ordinary
    sandbox and runs on. You do not have to wait for the end of the
    operation.

    Args:
        id (str):
        body (BuilderRelease):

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
        )
    ).parsed
