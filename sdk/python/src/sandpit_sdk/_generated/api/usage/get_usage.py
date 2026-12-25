import datetime
from http import HTTPStatus
from typing import Any

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...models.usage_group import UsageGroup
from ...models.usage_report import UsageReport
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    since: datetime.datetime | Unset = UNSET,
    by: UsageGroup | Unset = UNSET,
    sandbox: str | Unset = UNSET,
) -> dict[str, Any]:

    params: dict[str, Any] = {}

    json_since: str | Unset = UNSET
    if not isinstance(since, Unset):
        json_since = since.isoformat()
    params["since"] = json_since

    json_by: str | Unset = UNSET
    if not isinstance(by, Unset):
        json_by = by.value

    params["by"] = json_by

    params["sandbox"] = sandbox

    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/usage",
        "params": params,
    }

    return _kwargs


def _parse_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Error | UsageReport:
    if response.status_code == 200:
        response_200 = UsageReport.from_dict(response.json())

        return response_200

    response_default = Error.from_dict(response.json())

    return response_default


def _build_response(
    *, client: AuthenticatedClient | Client, response: httpx2.Response
) -> Response[Error | UsageReport]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    since: datetime.datetime | Unset = UNSET,
    by: UsageGroup | Unset = UNSET,
    sandbox: str | Unset = UNSET,
) -> Response[Error | UsageReport]:
    """Get the tokens and the estimated cost of the agents.

     The gateway counts the tokens in the answers of the model APIs that
    it decrypts. The numbers stay after a sandbox is removed. The daemon
    keeps only numbers and names, no text of a request or an answer.

    A cost is an estimate, from a price table and the setting
    `usage.prices`. A request with the login of a subscription has
    tokens and no cost.

    Args:
        since (datetime.datetime | Unset):
        by (UsageGroup | Unset): What one item of a usage report stands for. A day is a day in the
            time zone of the daemon.
        sandbox (str | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | UsageReport]
    """

    kwargs = _get_kwargs(
        since=since,
        by=by,
        sandbox=sandbox,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    *,
    client: AuthenticatedClient | Client,
    since: datetime.datetime | Unset = UNSET,
    by: UsageGroup | Unset = UNSET,
    sandbox: str | Unset = UNSET,
) -> Error | UsageReport | None:
    """Get the tokens and the estimated cost of the agents.

     The gateway counts the tokens in the answers of the model APIs that
    it decrypts. The numbers stay after a sandbox is removed. The daemon
    keeps only numbers and names, no text of a request or an answer.

    A cost is an estimate, from a price table and the setting
    `usage.prices`. A request with the login of a subscription has
    tokens and no cost.

    Args:
        since (datetime.datetime | Unset):
        by (UsageGroup | Unset): What one item of a usage report stands for. A day is a day in the
            time zone of the daemon.
        sandbox (str | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | UsageReport
    """

    return sync_detailed(
        client=client,
        since=since,
        by=by,
        sandbox=sandbox,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    since: datetime.datetime | Unset = UNSET,
    by: UsageGroup | Unset = UNSET,
    sandbox: str | Unset = UNSET,
) -> Response[Error | UsageReport]:
    """Get the tokens and the estimated cost of the agents.

     The gateway counts the tokens in the answers of the model APIs that
    it decrypts. The numbers stay after a sandbox is removed. The daemon
    keeps only numbers and names, no text of a request or an answer.

    A cost is an estimate, from a price table and the setting
    `usage.prices`. A request with the login of a subscription has
    tokens and no cost.

    Args:
        since (datetime.datetime | Unset):
        by (UsageGroup | Unset): What one item of a usage report stands for. A day is a day in the
            time zone of the daemon.
        sandbox (str | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | UsageReport]
    """

    kwargs = _get_kwargs(
        since=since,
        by=by,
        sandbox=sandbox,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    since: datetime.datetime | Unset = UNSET,
    by: UsageGroup | Unset = UNSET,
    sandbox: str | Unset = UNSET,
) -> Error | UsageReport | None:
    """Get the tokens and the estimated cost of the agents.

     The gateway counts the tokens in the answers of the model APIs that
    it decrypts. The numbers stay after a sandbox is removed. The daemon
    keeps only numbers and names, no text of a request or an answer.

    A cost is an estimate, from a price table and the setting
    `usage.prices`. A request with the login of a subscription has
    tokens and no cost.

    Args:
        since (datetime.datetime | Unset):
        by (UsageGroup | Unset): What one item of a usage report stands for. A day is a day in the
            time zone of the daemon.
        sandbox (str | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | UsageReport
    """

    return (
        await asyncio_detailed(
            client=client,
            since=since,
            by=by,
            sandbox=sandbox,
        )
    ).parsed
