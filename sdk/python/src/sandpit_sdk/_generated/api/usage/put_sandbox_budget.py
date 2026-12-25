from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.budget import Budget
from ...models.budget_status import BudgetStatus
from ...models.error import Error
from ...types import Response


def _get_kwargs(
    id: str,
    *,
    body: Budget,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}

    _kwargs: dict[str, Any] = {
        "method": "put",
        "url": "/v1/sandboxes/{id}/budget".format(
            id=quote(str(id), safe=""),
        ),
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> BudgetStatus | Error:
    if response.status_code == 200:
        response_200 = BudgetStatus.from_dict(response.json())

        return response_200

    response_default = Error.from_dict(response.json())

    return response_default


def _build_response(
    *, client: AuthenticatedClient | Client, response: httpx2.Response
) -> Response[BudgetStatus | Error]:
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
    body: Budget,
) -> Response[BudgetStatus | Error]:
    """Give a sandbox its own budget.

     The budget wins over `usage.budget` of the settings. A budget with
    no `tokens` and no `cost_usd` means no limit for the sandbox. It
    applies to the next request to a model API. Usage from before the
    change counts too.

    Args:
        id (str):
        body (Budget): A limit for the tokens or the money of a sandbox.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[BudgetStatus | Error]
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
    body: Budget,
) -> BudgetStatus | Error | None:
    """Give a sandbox its own budget.

     The budget wins over `usage.budget` of the settings. A budget with
    no `tokens` and no `cost_usd` means no limit for the sandbox. It
    applies to the next request to a model API. Usage from before the
    change counts too.

    Args:
        id (str):
        body (Budget): A limit for the tokens or the money of a sandbox.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        BudgetStatus | Error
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
    body: Budget,
) -> Response[BudgetStatus | Error]:
    """Give a sandbox its own budget.

     The budget wins over `usage.budget` of the settings. A budget with
    no `tokens` and no `cost_usd` means no limit for the sandbox. It
    applies to the next request to a model API. Usage from before the
    change counts too.

    Args:
        id (str):
        body (Budget): A limit for the tokens or the money of a sandbox.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[BudgetStatus | Error]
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
    body: Budget,
) -> BudgetStatus | Error | None:
    """Give a sandbox its own budget.

     The budget wins over `usage.budget` of the settings. A budget with
    no `tokens` and no `cost_usd` means no limit for the sandbox. It
    applies to the next request to a model API. Usage from before the
    change counts too.

    Args:
        id (str):
        body (Budget): A limit for the tokens or the money of a sandbox.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        BudgetStatus | Error
    """

    return (
        await asyncio_detailed(
            id=id,
            client=client,
            body=body,
        )
    ).parsed
