from http import HTTPStatus
from typing import Any, cast
from urllib.parse import quote

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...models.skill_scope import SkillScope
from ...types import UNSET, Response, Unset


def _get_kwargs(
    skill: str,
    *,
    scope: SkillScope | Unset = UNSET,
    workspace: str | Unset = UNSET,
) -> dict[str, Any]:

    params: dict[str, Any] = {}

    json_scope: str | Unset = UNSET
    if not isinstance(scope, Unset):
        json_scope = scope.value

    params["scope"] = json_scope

    params["workspace"] = workspace

    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}

    _kwargs: dict[str, Any] = {
        "method": "delete",
        "url": "/v1/skills/{skill}".format(
            skill=quote(str(skill), safe=""),
        ),
        "params": params,
    }

    return _kwargs


def _parse_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Any | Error:
    if response.status_code == 204:
        response_204 = cast(Any, None)
        return response_204

    response_default = Error.from_dict(response.json())

    return response_default


def _build_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Response[Any | Error]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    skill: str,
    *,
    client: AuthenticatedClient | Client,
    scope: SkillScope | Unset = UNSET,
    workspace: str | Unset = UNSET,
) -> Response[Any | Error]:
    """Remove a skill.

    Args:
        skill (str):
        scope (SkillScope | Unset):
        workspace (str | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Any | Error]
    """

    kwargs = _get_kwargs(
        skill=skill,
        scope=scope,
        workspace=workspace,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    skill: str,
    *,
    client: AuthenticatedClient | Client,
    scope: SkillScope | Unset = UNSET,
    workspace: str | Unset = UNSET,
) -> Any | Error | None:
    """Remove a skill.

    Args:
        skill (str):
        scope (SkillScope | Unset):
        workspace (str | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Any | Error
    """

    return sync_detailed(
        skill=skill,
        client=client,
        scope=scope,
        workspace=workspace,
    ).parsed


async def asyncio_detailed(
    skill: str,
    *,
    client: AuthenticatedClient | Client,
    scope: SkillScope | Unset = UNSET,
    workspace: str | Unset = UNSET,
) -> Response[Any | Error]:
    """Remove a skill.

    Args:
        skill (str):
        scope (SkillScope | Unset):
        workspace (str | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Any | Error]
    """

    kwargs = _get_kwargs(
        skill=skill,
        scope=scope,
        workspace=workspace,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    skill: str,
    *,
    client: AuthenticatedClient | Client,
    scope: SkillScope | Unset = UNSET,
    workspace: str | Unset = UNSET,
) -> Any | Error | None:
    """Remove a skill.

    Args:
        skill (str):
        scope (SkillScope | Unset):
        workspace (str | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Any | Error
    """

    return (
        await asyncio_detailed(
            skill=skill,
            client=client,
            scope=scope,
            workspace=workspace,
        )
    ).parsed
