from http import HTTPStatus
from typing import Any

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...models.skill import Skill
from ...models.skill_scope import SkillScope
from ...types import UNSET, File, Response, Unset


def _get_kwargs(
    *,
    body: File,
    source: str,
    name: str | Unset = UNSET,
    commit: str | Unset = UNSET,
    ref: str | Unset = UNSET,
    path: str | Unset = UNSET,
    scope: SkillScope | Unset = UNSET,
    workspace: str | Unset = UNSET,
    agents: str | Unset = UNSET,
    replace: bool | Unset = False,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}

    params: dict[str, Any] = {}

    params["source"] = source

    params["name"] = name

    params["commit"] = commit

    params["ref"] = ref

    params["path"] = path

    json_scope: str | Unset = UNSET
    if not isinstance(scope, Unset):
        json_scope = scope.value

    params["scope"] = json_scope

    params["workspace"] = workspace

    params["agents"] = agents

    params["replace"] = replace

    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/skills",
        "params": params,
    }

    _kwargs["content"] = body.payload
    headers["Content-Type"] = "application/x-tar"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Error | Skill:
    if response.status_code == 200:
        response_200 = Skill.from_dict(response.json())

        return response_200

    response_default = Error.from_dict(response.json())

    return response_default


def _build_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Response[Error | Skill]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: File,
    source: str,
    name: str | Unset = UNSET,
    commit: str | Unset = UNSET,
    ref: str | Unset = UNSET,
    path: str | Unset = UNSET,
    scope: SkillScope | Unset = UNSET,
    workspace: str | Unset = UNSET,
    agents: str | Unset = UNSET,
    replace: bool | Unset = False,
) -> Response[Error | Skill]:
    """Add a skill, or replace one.

     The body is a tar stream with the files of one skill. `SKILL.md` is
    in the top folder. The stream has only files and folders, at most
    2000 files and 64 MiB. A sandbox gets the skill read-only at its next
    start.

    Args:
        source (str):
        name (str | Unset):
        commit (str | Unset):
        ref (str | Unset):
        path (str | Unset):
        scope (SkillScope | Unset):
        workspace (str | Unset):
        agents (str | Unset):
        replace (bool | Unset):  Default: False.
        body (File):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | Skill]
    """

    kwargs = _get_kwargs(
        body=body,
        source=source,
        name=name,
        commit=commit,
        ref=ref,
        path=path,
        scope=scope,
        workspace=workspace,
        agents=agents,
        replace=replace,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    *,
    client: AuthenticatedClient | Client,
    body: File,
    source: str,
    name: str | Unset = UNSET,
    commit: str | Unset = UNSET,
    ref: str | Unset = UNSET,
    path: str | Unset = UNSET,
    scope: SkillScope | Unset = UNSET,
    workspace: str | Unset = UNSET,
    agents: str | Unset = UNSET,
    replace: bool | Unset = False,
) -> Error | Skill | None:
    """Add a skill, or replace one.

     The body is a tar stream with the files of one skill. `SKILL.md` is
    in the top folder. The stream has only files and folders, at most
    2000 files and 64 MiB. A sandbox gets the skill read-only at its next
    start.

    Args:
        source (str):
        name (str | Unset):
        commit (str | Unset):
        ref (str | Unset):
        path (str | Unset):
        scope (SkillScope | Unset):
        workspace (str | Unset):
        agents (str | Unset):
        replace (bool | Unset):  Default: False.
        body (File):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | Skill
    """

    return sync_detailed(
        client=client,
        body=body,
        source=source,
        name=name,
        commit=commit,
        ref=ref,
        path=path,
        scope=scope,
        workspace=workspace,
        agents=agents,
        replace=replace,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: File,
    source: str,
    name: str | Unset = UNSET,
    commit: str | Unset = UNSET,
    ref: str | Unset = UNSET,
    path: str | Unset = UNSET,
    scope: SkillScope | Unset = UNSET,
    workspace: str | Unset = UNSET,
    agents: str | Unset = UNSET,
    replace: bool | Unset = False,
) -> Response[Error | Skill]:
    """Add a skill, or replace one.

     The body is a tar stream with the files of one skill. `SKILL.md` is
    in the top folder. The stream has only files and folders, at most
    2000 files and 64 MiB. A sandbox gets the skill read-only at its next
    start.

    Args:
        source (str):
        name (str | Unset):
        commit (str | Unset):
        ref (str | Unset):
        path (str | Unset):
        scope (SkillScope | Unset):
        workspace (str | Unset):
        agents (str | Unset):
        replace (bool | Unset):  Default: False.
        body (File):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | Skill]
    """

    kwargs = _get_kwargs(
        body=body,
        source=source,
        name=name,
        commit=commit,
        ref=ref,
        path=path,
        scope=scope,
        workspace=workspace,
        agents=agents,
        replace=replace,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    body: File,
    source: str,
    name: str | Unset = UNSET,
    commit: str | Unset = UNSET,
    ref: str | Unset = UNSET,
    path: str | Unset = UNSET,
    scope: SkillScope | Unset = UNSET,
    workspace: str | Unset = UNSET,
    agents: str | Unset = UNSET,
    replace: bool | Unset = False,
) -> Error | Skill | None:
    """Add a skill, or replace one.

     The body is a tar stream with the files of one skill. `SKILL.md` is
    in the top folder. The stream has only files and folders, at most
    2000 files and 64 MiB. A sandbox gets the skill read-only at its next
    start.

    Args:
        source (str):
        name (str | Unset):
        commit (str | Unset):
        ref (str | Unset):
        path (str | Unset):
        scope (SkillScope | Unset):
        workspace (str | Unset):
        agents (str | Unset):
        replace (bool | Unset):  Default: False.
        body (File):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | Skill
    """

    return (
        await asyncio_detailed(
            client=client,
            body=body,
            source=source,
            name=name,
            commit=commit,
            ref=ref,
            path=path,
            scope=scope,
            workspace=workspace,
            agents=agents,
            replace=replace,
        )
    ).parsed
