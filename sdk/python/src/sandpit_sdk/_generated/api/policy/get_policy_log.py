import datetime
from http import HTTPStatus
from typing import Any

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...models.get_policy_log_decision import GetPolicyLogDecision
from ...models.network_record import NetworkRecord
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    sandbox: str | Unset = UNSET,
    decision: GetPolicyLogDecision | Unset = UNSET,
    since: datetime.datetime | Unset = UNSET,
    host: str | Unset = UNSET,
    rule: str | Unset = UNSET,
    limit: int | Unset = 100,
) -> dict[str, Any]:

    params: dict[str, Any] = {}

    params["sandbox"] = sandbox

    json_decision: str | Unset = UNSET
    if not isinstance(decision, Unset):
        json_decision = decision.value

    params["decision"] = json_decision

    json_since: str | Unset = UNSET
    if not isinstance(since, Unset):
        json_since = since.isoformat()
    params["since"] = json_since

    params["host"] = host

    params["rule"] = rule

    params["limit"] = limit

    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/policy/log",
        "params": params,
    }

    return _kwargs


def _parse_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Error | list[NetworkRecord]:
    if response.status_code == 200:
        response_200 = []
        _response_200 = response.json()
        for response_200_item_data in _response_200:
            response_200_item = NetworkRecord.from_dict(response_200_item_data)

            response_200.append(response_200_item)

        return response_200

    response_default = Error.from_dict(response.json())

    return response_default


def _build_response(
    *, client: AuthenticatedClient | Client, response: httpx2.Response
) -> Response[Error | list[NetworkRecord]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    sandbox: str | Unset = UNSET,
    decision: GetPolicyLogDecision | Unset = UNSET,
    since: datetime.datetime | Unset = UNSET,
    host: str | Unset = UNSET,
    rule: str | Unset = UNSET,
    limit: int | Unset = 100,
) -> Response[Error | list[NetworkRecord]]:
    """Get network decision records, newest last.

    Args:
        sandbox (str | Unset):
        decision (GetPolicyLogDecision | Unset):
        since (datetime.datetime | Unset):
        host (str | Unset):
        rule (str | Unset):
        limit (int | Unset):  Default: 100.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | list[NetworkRecord]]
    """

    kwargs = _get_kwargs(
        sandbox=sandbox,
        decision=decision,
        since=since,
        host=host,
        rule=rule,
        limit=limit,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    *,
    client: AuthenticatedClient | Client,
    sandbox: str | Unset = UNSET,
    decision: GetPolicyLogDecision | Unset = UNSET,
    since: datetime.datetime | Unset = UNSET,
    host: str | Unset = UNSET,
    rule: str | Unset = UNSET,
    limit: int | Unset = 100,
) -> Error | list[NetworkRecord] | None:
    """Get network decision records, newest last.

    Args:
        sandbox (str | Unset):
        decision (GetPolicyLogDecision | Unset):
        since (datetime.datetime | Unset):
        host (str | Unset):
        rule (str | Unset):
        limit (int | Unset):  Default: 100.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | list[NetworkRecord]
    """

    return sync_detailed(
        client=client,
        sandbox=sandbox,
        decision=decision,
        since=since,
        host=host,
        rule=rule,
        limit=limit,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    sandbox: str | Unset = UNSET,
    decision: GetPolicyLogDecision | Unset = UNSET,
    since: datetime.datetime | Unset = UNSET,
    host: str | Unset = UNSET,
    rule: str | Unset = UNSET,
    limit: int | Unset = 100,
) -> Response[Error | list[NetworkRecord]]:
    """Get network decision records, newest last.

    Args:
        sandbox (str | Unset):
        decision (GetPolicyLogDecision | Unset):
        since (datetime.datetime | Unset):
        host (str | Unset):
        rule (str | Unset):
        limit (int | Unset):  Default: 100.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | list[NetworkRecord]]
    """

    kwargs = _get_kwargs(
        sandbox=sandbox,
        decision=decision,
        since=since,
        host=host,
        rule=rule,
        limit=limit,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    sandbox: str | Unset = UNSET,
    decision: GetPolicyLogDecision | Unset = UNSET,
    since: datetime.datetime | Unset = UNSET,
    host: str | Unset = UNSET,
    rule: str | Unset = UNSET,
    limit: int | Unset = 100,
) -> Error | list[NetworkRecord] | None:
    """Get network decision records, newest last.

    Args:
        sandbox (str | Unset):
        decision (GetPolicyLogDecision | Unset):
        since (datetime.datetime | Unset):
        host (str | Unset):
        rule (str | Unset):
        limit (int | Unset):  Default: 100.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | list[NetworkRecord]
    """

    return (
        await asyncio_detailed(
            client=client,
            sandbox=sandbox,
            decision=decision,
            since=since,
            host=host,
            rule=rule,
            limit=limit,
        )
    ).parsed
