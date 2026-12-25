from http import HTTPStatus
from typing import Any

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...models.template_prune import TemplatePrune
from ...models.template_prune_result import TemplatePruneResult
from ...types import Response


def _get_kwargs(
    *,
    body: TemplatePrune,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/templates/prune",
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Error | TemplatePruneResult:
    if response.status_code == 200:
        response_200 = TemplatePruneResult.from_dict(response.json())

        return response_200

    response_default = Error.from_dict(response.json())

    return response_default


def _build_response(
    *, client: AuthenticatedClient | Client, response: httpx2.Response
) -> Response[Error | TemplatePruneResult]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: TemplatePrune,
) -> Response[Error | TemplatePruneResult]:
    """Remove templates and files that no sandbox uses.

     Removes the templates that have no reference any more and the files
    that a pull left when it stopped. With `all`, it also removes each
    template that no sandbox uses. Kits stay. While a pull or a create
    runs, the answer is `409 conflict`. The answer is the same when the
    daemon cannot read the state file of a sandbox, because it does not
    know the template of that sandbox.

    Args:
        body (TemplatePrune):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | TemplatePruneResult]
    """

    kwargs = _get_kwargs(
        body=body,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    *,
    client: AuthenticatedClient | Client,
    body: TemplatePrune,
) -> Error | TemplatePruneResult | None:
    """Remove templates and files that no sandbox uses.

     Removes the templates that have no reference any more and the files
    that a pull left when it stopped. With `all`, it also removes each
    template that no sandbox uses. Kits stay. While a pull or a create
    runs, the answer is `409 conflict`. The answer is the same when the
    daemon cannot read the state file of a sandbox, because it does not
    know the template of that sandbox.

    Args:
        body (TemplatePrune):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | TemplatePruneResult
    """

    return sync_detailed(
        client=client,
        body=body,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: TemplatePrune,
) -> Response[Error | TemplatePruneResult]:
    """Remove templates and files that no sandbox uses.

     Removes the templates that have no reference any more and the files
    that a pull left when it stopped. With `all`, it also removes each
    template that no sandbox uses. Kits stay. While a pull or a create
    runs, the answer is `409 conflict`. The answer is the same when the
    daemon cannot read the state file of a sandbox, because it does not
    know the template of that sandbox.

    Args:
        body (TemplatePrune):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | TemplatePruneResult]
    """

    kwargs = _get_kwargs(
        body=body,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    body: TemplatePrune,
) -> Error | TemplatePruneResult | None:
    """Remove templates and files that no sandbox uses.

     Removes the templates that have no reference any more and the files
    that a pull left when it stopped. With `all`, it also removes each
    template that no sandbox uses. Kits stay. While a pull or a create
    runs, the answer is `409 conflict`. The answer is the same when the
    daemon cannot read the state file of a sandbox, because it does not
    know the template of that sandbox.

    Args:
        body (TemplatePrune):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | TemplatePruneResult
    """

    return (
        await asyncio_detailed(
            client=client,
            body=body,
        )
    ).parsed
