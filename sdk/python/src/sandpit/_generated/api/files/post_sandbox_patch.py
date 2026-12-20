from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...models.review_patch import ReviewPatch
from ...types import Response


def _get_kwargs(
    id: str,
    *,
    body: ReviewPatch,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/sandboxes/{id}/diff/patch".format(
            id=quote(str(id), safe=""),
        ),
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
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
    id: str,
    *,
    client: AuthenticatedClient | Client,
    body: ReviewPatch,
) -> Response[Error | str]:
    """Get the patch of the changes that the client saw.

     The same as `GET`, with the options in the body. With `expect`,
    the daemon first checks that the changes are exactly the changes
    of `expect`, with the digests that `GET /v1/sandboxes/{id}/diff`
    gave. Else the answer is `conflict`, and there is no patch. The
    guest reads the files again for the patch, and the daemon checks
    the files against these digests. So when you send the same
    `expect` items to `POST /v1/sandboxes/{id}/apply`, the apply
    writes only the content that the patch showed. The largest
    request body is 8 MiB.

    Args:
        id (str):
        body (ReviewPatch):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | str]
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
    body: ReviewPatch,
) -> Error | str | None:
    """Get the patch of the changes that the client saw.

     The same as `GET`, with the options in the body. With `expect`,
    the daemon first checks that the changes are exactly the changes
    of `expect`, with the digests that `GET /v1/sandboxes/{id}/diff`
    gave. Else the answer is `conflict`, and there is no patch. The
    guest reads the files again for the patch, and the daemon checks
    the files against these digests. So when you send the same
    `expect` items to `POST /v1/sandboxes/{id}/apply`, the apply
    writes only the content that the patch showed. The largest
    request body is 8 MiB.

    Args:
        id (str):
        body (ReviewPatch):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | str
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
    body: ReviewPatch,
) -> Response[Error | str]:
    """Get the patch of the changes that the client saw.

     The same as `GET`, with the options in the body. With `expect`,
    the daemon first checks that the changes are exactly the changes
    of `expect`, with the digests that `GET /v1/sandboxes/{id}/diff`
    gave. Else the answer is `conflict`, and there is no patch. The
    guest reads the files again for the patch, and the daemon checks
    the files against these digests. So when you send the same
    `expect` items to `POST /v1/sandboxes/{id}/apply`, the apply
    writes only the content that the patch showed. The largest
    request body is 8 MiB.

    Args:
        id (str):
        body (ReviewPatch):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | str]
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
    body: ReviewPatch,
) -> Error | str | None:
    """Get the patch of the changes that the client saw.

     The same as `GET`, with the options in the body. With `expect`,
    the daemon first checks that the changes are exactly the changes
    of `expect`, with the digests that `GET /v1/sandboxes/{id}/diff`
    gave. Else the answer is `conflict`, and there is no patch. The
    guest reads the files again for the patch, and the daemon checks
    the files against these digests. So when you send the same
    `expect` items to `POST /v1/sandboxes/{id}/apply`, the apply
    writes only the content that the patch showed. The largest
    request body is 8 MiB.

    Args:
        id (str):
        body (ReviewPatch):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | str
    """

    return (
        await asyncio_detailed(
            id=id,
            client=client,
            body=body,
        )
    ).parsed
