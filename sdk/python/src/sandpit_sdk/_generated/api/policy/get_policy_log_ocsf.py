import datetime
from http import HTTPStatus
from typing import Any, cast

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...models.get_policy_log_ocsf_decision import GetPolicyLogOcsfDecision
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    sandbox: str | Unset = UNSET,
    decision: GetPolicyLogOcsfDecision | Unset = UNSET,
    since: datetime.datetime | Unset = UNSET,
    until: datetime.datetime | Unset = UNSET,
    host: str | Unset = UNSET,
    rule: str | Unset = UNSET,
    limit: int | Unset = 1000,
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

    json_until: str | Unset = UNSET
    if not isinstance(until, Unset):
        json_until = until.isoformat()
    params["until"] = json_until

    params["host"] = host

    params["rule"] = rule

    params["limit"] = limit

    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/policy/log/ocsf",
        "params": params,
    }

    return _kwargs


def _parse_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Error | str:
    if response.status_code == 200:
        response_200 = cast(str, response.content)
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
    *,
    client: AuthenticatedClient | Client,
    sandbox: str | Unset = UNSET,
    decision: GetPolicyLogOcsfDecision | Unset = UNSET,
    since: datetime.datetime | Unset = UNSET,
    until: datetime.datetime | Unset = UNSET,
    host: str | Unset = UNSET,
    rule: str | Unset = UNSET,
    limit: int | Unset = 1000,
) -> Response[Error | str]:
    """Get network decision records as OCSF records.

     Returns the records of `GET /v1/policy/log` as JSON lines, one OCSF
    1.10.0 record on each line, oldest first.

    Args:
        sandbox (str | Unset):
        decision (GetPolicyLogOcsfDecision | Unset):
        since (datetime.datetime | Unset):
        until (datetime.datetime | Unset):
        host (str | Unset):
        rule (str | Unset):
        limit (int | Unset):  Default: 1000.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | str]
    """

    kwargs = _get_kwargs(
        sandbox=sandbox,
        decision=decision,
        since=since,
        until=until,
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
    decision: GetPolicyLogOcsfDecision | Unset = UNSET,
    since: datetime.datetime | Unset = UNSET,
    until: datetime.datetime | Unset = UNSET,
    host: str | Unset = UNSET,
    rule: str | Unset = UNSET,
    limit: int | Unset = 1000,
) -> Error | str | None:
    """Get network decision records as OCSF records.

     Returns the records of `GET /v1/policy/log` as JSON lines, one OCSF
    1.10.0 record on each line, oldest first.

    Args:
        sandbox (str | Unset):
        decision (GetPolicyLogOcsfDecision | Unset):
        since (datetime.datetime | Unset):
        until (datetime.datetime | Unset):
        host (str | Unset):
        rule (str | Unset):
        limit (int | Unset):  Default: 1000.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | str
    """

    return sync_detailed(
        client=client,
        sandbox=sandbox,
        decision=decision,
        since=since,
        until=until,
        host=host,
        rule=rule,
        limit=limit,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    sandbox: str | Unset = UNSET,
    decision: GetPolicyLogOcsfDecision | Unset = UNSET,
    since: datetime.datetime | Unset = UNSET,
    until: datetime.datetime | Unset = UNSET,
    host: str | Unset = UNSET,
    rule: str | Unset = UNSET,
    limit: int | Unset = 1000,
) -> Response[Error | str]:
    """Get network decision records as OCSF records.

     Returns the records of `GET /v1/policy/log` as JSON lines, one OCSF
    1.10.0 record on each line, oldest first.

    Args:
        sandbox (str | Unset):
        decision (GetPolicyLogOcsfDecision | Unset):
        since (datetime.datetime | Unset):
        until (datetime.datetime | Unset):
        host (str | Unset):
        rule (str | Unset):
        limit (int | Unset):  Default: 1000.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | str]
    """

    kwargs = _get_kwargs(
        sandbox=sandbox,
        decision=decision,
        since=since,
        until=until,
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
    decision: GetPolicyLogOcsfDecision | Unset = UNSET,
    since: datetime.datetime | Unset = UNSET,
    until: datetime.datetime | Unset = UNSET,
    host: str | Unset = UNSET,
    rule: str | Unset = UNSET,
    limit: int | Unset = 1000,
) -> Error | str | None:
    """Get network decision records as OCSF records.

     Returns the records of `GET /v1/policy/log` as JSON lines, one OCSF
    1.10.0 record on each line, oldest first.

    Args:
        sandbox (str | Unset):
        decision (GetPolicyLogOcsfDecision | Unset):
        since (datetime.datetime | Unset):
        until (datetime.datetime | Unset):
        host (str | Unset):
        rule (str | Unset):
        limit (int | Unset):  Default: 1000.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | str
    """

    return (
        await asyncio_detailed(
            client=client,
            sandbox=sandbox,
            decision=decision,
            since=since,
            until=until,
            host=host,
            rule=rule,
            limit=limit,
        )
    ).parsed
