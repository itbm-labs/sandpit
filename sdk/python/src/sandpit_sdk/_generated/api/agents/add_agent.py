from http import HTTPStatus
from typing import Any

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.agent_add import AgentAdd
from ...models.agent_info import AgentInfo
from ...models.error import Error
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    body: AgentAdd,
    idempotency_key: str | Unset = UNSET,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/agents",
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> AgentInfo | Error:
    if response.status_code == 201:
        response_201 = AgentInfo.from_dict(response.json())

        return response_201

    response_default = Error.from_dict(response.json())

    return response_default


def _build_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Response[AgentInfo | Error]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: AgentAdd,
    idempotency_key: str | Unset = UNSET,
) -> Response[AgentInfo | Error]:
    """Add an agent of the user.

     Checks an agent file and keeps it on the daemon host. New sandboxes
    can then use the agent. The sandboxes that exist do not change.

    The file gives the agent network hosts, credential services and
    commands. Before a client sends a file that the user did not write,
    it must show them (`AgentInfo`) and ask the user. It must also show
    the content of `files` and `workspace_trust`, and refuse an image or
    a kit in a path of the daemon host (`oci-layout:`,
    `docker-archive:`).

    A file that is not valid gives `invalid_argument`. The message has
    the line and the column of the first errors. When an agent file with
    the same name exists, the answer is `conflict`, unless `replace` is
    true.

    Args:
        idempotency_key (str | Unset):
        body (AgentAdd):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[AgentInfo | Error]
    """

    kwargs = _get_kwargs(
        body=body,
        idempotency_key=idempotency_key,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    *,
    client: AuthenticatedClient | Client,
    body: AgentAdd,
    idempotency_key: str | Unset = UNSET,
) -> AgentInfo | Error | None:
    """Add an agent of the user.

     Checks an agent file and keeps it on the daemon host. New sandboxes
    can then use the agent. The sandboxes that exist do not change.

    The file gives the agent network hosts, credential services and
    commands. Before a client sends a file that the user did not write,
    it must show them (`AgentInfo`) and ask the user. It must also show
    the content of `files` and `workspace_trust`, and refuse an image or
    a kit in a path of the daemon host (`oci-layout:`,
    `docker-archive:`).

    A file that is not valid gives `invalid_argument`. The message has
    the line and the column of the first errors. When an agent file with
    the same name exists, the answer is `conflict`, unless `replace` is
    true.

    Args:
        idempotency_key (str | Unset):
        body (AgentAdd):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        AgentInfo | Error
    """

    return sync_detailed(
        client=client,
        body=body,
        idempotency_key=idempotency_key,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: AgentAdd,
    idempotency_key: str | Unset = UNSET,
) -> Response[AgentInfo | Error]:
    """Add an agent of the user.

     Checks an agent file and keeps it on the daemon host. New sandboxes
    can then use the agent. The sandboxes that exist do not change.

    The file gives the agent network hosts, credential services and
    commands. Before a client sends a file that the user did not write,
    it must show them (`AgentInfo`) and ask the user. It must also show
    the content of `files` and `workspace_trust`, and refuse an image or
    a kit in a path of the daemon host (`oci-layout:`,
    `docker-archive:`).

    A file that is not valid gives `invalid_argument`. The message has
    the line and the column of the first errors. When an agent file with
    the same name exists, the answer is `conflict`, unless `replace` is
    true.

    Args:
        idempotency_key (str | Unset):
        body (AgentAdd):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[AgentInfo | Error]
    """

    kwargs = _get_kwargs(
        body=body,
        idempotency_key=idempotency_key,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    body: AgentAdd,
    idempotency_key: str | Unset = UNSET,
) -> AgentInfo | Error | None:
    """Add an agent of the user.

     Checks an agent file and keeps it on the daemon host. New sandboxes
    can then use the agent. The sandboxes that exist do not change.

    The file gives the agent network hosts, credential services and
    commands. Before a client sends a file that the user did not write,
    it must show them (`AgentInfo`) and ask the user. It must also show
    the content of `files` and `workspace_trust`, and refuse an image or
    a kit in a path of the daemon host (`oci-layout:`,
    `docker-archive:`).

    A file that is not valid gives `invalid_argument`. The message has
    the line and the column of the first errors. When an agent file with
    the same name exists, the answer is `conflict`, unless `replace` is
    true.

    Args:
        idempotency_key (str | Unset):
        body (AgentAdd):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        AgentInfo | Error
    """

    return (
        await asyncio_detailed(
            client=client,
            body=body,
            idempotency_key=idempotency_key,
        )
    ).parsed
