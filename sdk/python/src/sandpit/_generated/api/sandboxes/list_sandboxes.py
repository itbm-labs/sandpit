from http import HTTPStatus
from typing import Any

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...models.sandbox import Sandbox
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    workspace: str | Unset = UNSET,
    agent: str | Unset = UNSET,
    label: list[str] | Unset = UNSET,
    usage: bool | Unset = False,
    helpers: bool | Unset = False,
) -> dict[str, Any]:

    params: dict[str, Any] = {}

    params["workspace"] = workspace

    params["agent"] = agent

    json_label: list[str] | Unset = UNSET
    if not isinstance(label, Unset):
        json_label = label

    params["label"] = json_label

    params["usage"] = usage

    params["helpers"] = helpers

    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/sandboxes",
        "params": params,
    }

    return _kwargs


def _parse_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Error | list[Sandbox]:
    if response.status_code == 200:
        response_200 = []
        _response_200 = response.json()
        for response_200_item_data in _response_200:
            response_200_item = Sandbox.from_dict(response_200_item_data)

            response_200.append(response_200_item)

        return response_200

    response_default = Error.from_dict(response.json())

    return response_default


def _build_response(
    *, client: AuthenticatedClient | Client, response: httpx2.Response
) -> Response[Error | list[Sandbox]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    workspace: str | Unset = UNSET,
    agent: str | Unset = UNSET,
    label: list[str] | Unset = UNSET,
    usage: bool | Unset = False,
    helpers: bool | Unset = False,
) -> Response[Error | list[Sandbox]]:
    """List sandboxes.

    Args:
        workspace (str | Unset):
        agent (str | Unset):
        label (list[str] | Unset):
        usage (bool | Unset):  Default: False.
        helpers (bool | Unset):  Default: False.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | list[Sandbox]]
    """

    kwargs = _get_kwargs(
        workspace=workspace,
        agent=agent,
        label=label,
        usage=usage,
        helpers=helpers,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    *,
    client: AuthenticatedClient | Client,
    workspace: str | Unset = UNSET,
    agent: str | Unset = UNSET,
    label: list[str] | Unset = UNSET,
    usage: bool | Unset = False,
    helpers: bool | Unset = False,
) -> Error | list[Sandbox] | None:
    """List sandboxes.

    Args:
        workspace (str | Unset):
        agent (str | Unset):
        label (list[str] | Unset):
        usage (bool | Unset):  Default: False.
        helpers (bool | Unset):  Default: False.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | list[Sandbox]
    """

    return sync_detailed(
        client=client,
        workspace=workspace,
        agent=agent,
        label=label,
        usage=usage,
        helpers=helpers,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    workspace: str | Unset = UNSET,
    agent: str | Unset = UNSET,
    label: list[str] | Unset = UNSET,
    usage: bool | Unset = False,
    helpers: bool | Unset = False,
) -> Response[Error | list[Sandbox]]:
    """List sandboxes.

    Args:
        workspace (str | Unset):
        agent (str | Unset):
        label (list[str] | Unset):
        usage (bool | Unset):  Default: False.
        helpers (bool | Unset):  Default: False.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | list[Sandbox]]
    """

    kwargs = _get_kwargs(
        workspace=workspace,
        agent=agent,
        label=label,
        usage=usage,
        helpers=helpers,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    workspace: str | Unset = UNSET,
    agent: str | Unset = UNSET,
    label: list[str] | Unset = UNSET,
    usage: bool | Unset = False,
    helpers: bool | Unset = False,
) -> Error | list[Sandbox] | None:
    """List sandboxes.

    Args:
        workspace (str | Unset):
        agent (str | Unset):
        label (list[str] | Unset):
        usage (bool | Unset):  Default: False.
        helpers (bool | Unset):  Default: False.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | list[Sandbox]
    """

    return (
        await asyncio_detailed(
            client=client,
            workspace=workspace,
            agent=agent,
            label=label,
            usage=usage,
            helpers=helpers,
        )
    ).parsed
