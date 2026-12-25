from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.agent_update import AgentUpdate
from ...models.error import Error
from ...models.operation import Operation
from ...types import UNSET, Response, Unset


def _get_kwargs(
    name: str,
    *,
    body: AgentUpdate,
    idempotency_key: str | Unset = UNSET,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/agents/{name}/update".format(
            name=quote(str(name), safe=""),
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
    name: str,
    *,
    client: AuthenticatedClient | Client,
    body: AgentUpdate,
    idempotency_key: str | Unset = UNSET,
) -> Response[Error | Operation]:
    """Give new sandboxes another version of an agent.

     Makes the template with another version of the agent, and then
    writes the setting `agents.<name>.version`. The daemon gets the
    version and the checksums of its files from the vendor of the
    agent, and records them: a later use of the version checks the
    same checksums. A failed update does not change the setting.

    The sandboxes that exist keep their template, and so their version
    of the agent.

    The operation has the kind `agent.update`. Its `template` field has
    the template when it ends, and `template.agent_version` the version.

    An agent with a template in the settings gives `conflict`, and an
    agent with no version (`shell`) gives `invalid_argument`.

    Args:
        name (str):
        idempotency_key (str | Unset):
        body (AgentUpdate):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | Operation]
    """

    kwargs = _get_kwargs(
        name=name,
        body=body,
        idempotency_key=idempotency_key,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    name: str,
    *,
    client: AuthenticatedClient | Client,
    body: AgentUpdate,
    idempotency_key: str | Unset = UNSET,
) -> Error | Operation | None:
    """Give new sandboxes another version of an agent.

     Makes the template with another version of the agent, and then
    writes the setting `agents.<name>.version`. The daemon gets the
    version and the checksums of its files from the vendor of the
    agent, and records them: a later use of the version checks the
    same checksums. A failed update does not change the setting.

    The sandboxes that exist keep their template, and so their version
    of the agent.

    The operation has the kind `agent.update`. Its `template` field has
    the template when it ends, and `template.agent_version` the version.

    An agent with a template in the settings gives `conflict`, and an
    agent with no version (`shell`) gives `invalid_argument`.

    Args:
        name (str):
        idempotency_key (str | Unset):
        body (AgentUpdate):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | Operation
    """

    return sync_detailed(
        name=name,
        client=client,
        body=body,
        idempotency_key=idempotency_key,
    ).parsed


async def asyncio_detailed(
    name: str,
    *,
    client: AuthenticatedClient | Client,
    body: AgentUpdate,
    idempotency_key: str | Unset = UNSET,
) -> Response[Error | Operation]:
    """Give new sandboxes another version of an agent.

     Makes the template with another version of the agent, and then
    writes the setting `agents.<name>.version`. The daemon gets the
    version and the checksums of its files from the vendor of the
    agent, and records them: a later use of the version checks the
    same checksums. A failed update does not change the setting.

    The sandboxes that exist keep their template, and so their version
    of the agent.

    The operation has the kind `agent.update`. Its `template` field has
    the template when it ends, and `template.agent_version` the version.

    An agent with a template in the settings gives `conflict`, and an
    agent with no version (`shell`) gives `invalid_argument`.

    Args:
        name (str):
        idempotency_key (str | Unset):
        body (AgentUpdate):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | Operation]
    """

    kwargs = _get_kwargs(
        name=name,
        body=body,
        idempotency_key=idempotency_key,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    name: str,
    *,
    client: AuthenticatedClient | Client,
    body: AgentUpdate,
    idempotency_key: str | Unset = UNSET,
) -> Error | Operation | None:
    """Give new sandboxes another version of an agent.

     Makes the template with another version of the agent, and then
    writes the setting `agents.<name>.version`. The daemon gets the
    version and the checksums of its files from the vendor of the
    agent, and records them: a later use of the version checks the
    same checksums. A failed update does not change the setting.

    The sandboxes that exist keep their template, and so their version
    of the agent.

    The operation has the kind `agent.update`. Its `template` field has
    the template when it ends, and `template.agent_version` the version.

    An agent with a template in the settings gives `conflict`, and an
    agent with no version (`shell`) gives `invalid_argument`.

    Args:
        name (str):
        idempotency_key (str | Unset):
        body (AgentUpdate):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | Operation
    """

    return (
        await asyncio_detailed(
            name=name,
            client=client,
            body=body,
            idempotency_key=idempotency_key,
        )
    ).parsed
