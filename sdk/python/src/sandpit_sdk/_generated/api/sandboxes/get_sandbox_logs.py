from http import HTTPStatus
from typing import Any, cast
from urllib.parse import quote

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...models.sandbox_log_source import SandboxLogSource
from ...types import UNSET, Response, Unset


def _get_kwargs(
    id: str,
    *,
    source: SandboxLogSource | Unset = UNSET,
    tail: int | Unset = UNSET,
    follow: bool | Unset = False,
) -> dict[str, Any]:

    params: dict[str, Any] = {}

    json_source: str | Unset = UNSET
    if not isinstance(source, Unset):
        json_source = source.value

    params["source"] = json_source

    params["tail"] = tail

    params["follow"] = follow

    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/sandboxes/{id}/logs".format(
            id=quote(str(id), safe=""),
        ),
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
    id: str,
    *,
    client: AuthenticatedClient | Client,
    source: SandboxLogSource | Unset = UNSET,
    tail: int | Unset = UNSET,
    follow: bool | Unset = False,
) -> Response[Error | str]:
    """Read the logs of a sandbox.

     Gives the output of the agent session and the log of the helper
    process of the sandbox, sorted by time. Each line of the answer is one
    `SandboxLogEntry`. The daemon keeps the logs after the sandbox stops,
    and removes them with the sandbox. It keeps only the last output, up
    to 12 MiB for the agent and 3 MiB for the helper.

    The agent output has the text of the terminal, with no control
    characters and no terminal commands. A line that the agent writes again
    and again, for example a progress bar, is there one time. The last
    entries are the lines that are on the terminal now.

    The agent output is untrusted data of the sandbox. It can have what the
    user typed and what the agent showed, so the route needs the scope
    `run`.

    Args:
        id (str):
        source (SandboxLogSource | Unset): `agent`: the output of the agent session. `helper`: the
            log of the
            helper process, which runs the sandbox on the host.
        tail (int | Unset):
        follow (bool | Unset):  Default: False.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | str]
    """

    kwargs = _get_kwargs(
        id=id,
        source=source,
        tail=tail,
        follow=follow,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    source: SandboxLogSource | Unset = UNSET,
    tail: int | Unset = UNSET,
    follow: bool | Unset = False,
) -> Error | str | None:
    """Read the logs of a sandbox.

     Gives the output of the agent session and the log of the helper
    process of the sandbox, sorted by time. Each line of the answer is one
    `SandboxLogEntry`. The daemon keeps the logs after the sandbox stops,
    and removes them with the sandbox. It keeps only the last output, up
    to 12 MiB for the agent and 3 MiB for the helper.

    The agent output has the text of the terminal, with no control
    characters and no terminal commands. A line that the agent writes again
    and again, for example a progress bar, is there one time. The last
    entries are the lines that are on the terminal now.

    The agent output is untrusted data of the sandbox. It can have what the
    user typed and what the agent showed, so the route needs the scope
    `run`.

    Args:
        id (str):
        source (SandboxLogSource | Unset): `agent`: the output of the agent session. `helper`: the
            log of the
            helper process, which runs the sandbox on the host.
        tail (int | Unset):
        follow (bool | Unset):  Default: False.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | str
    """

    return sync_detailed(
        id=id,
        client=client,
        source=source,
        tail=tail,
        follow=follow,
    ).parsed


async def asyncio_detailed(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    source: SandboxLogSource | Unset = UNSET,
    tail: int | Unset = UNSET,
    follow: bool | Unset = False,
) -> Response[Error | str]:
    """Read the logs of a sandbox.

     Gives the output of the agent session and the log of the helper
    process of the sandbox, sorted by time. Each line of the answer is one
    `SandboxLogEntry`. The daemon keeps the logs after the sandbox stops,
    and removes them with the sandbox. It keeps only the last output, up
    to 12 MiB for the agent and 3 MiB for the helper.

    The agent output has the text of the terminal, with no control
    characters and no terminal commands. A line that the agent writes again
    and again, for example a progress bar, is there one time. The last
    entries are the lines that are on the terminal now.

    The agent output is untrusted data of the sandbox. It can have what the
    user typed and what the agent showed, so the route needs the scope
    `run`.

    Args:
        id (str):
        source (SandboxLogSource | Unset): `agent`: the output of the agent session. `helper`: the
            log of the
            helper process, which runs the sandbox on the host.
        tail (int | Unset):
        follow (bool | Unset):  Default: False.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | str]
    """

    kwargs = _get_kwargs(
        id=id,
        source=source,
        tail=tail,
        follow=follow,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    source: SandboxLogSource | Unset = UNSET,
    tail: int | Unset = UNSET,
    follow: bool | Unset = False,
) -> Error | str | None:
    """Read the logs of a sandbox.

     Gives the output of the agent session and the log of the helper
    process of the sandbox, sorted by time. Each line of the answer is one
    `SandboxLogEntry`. The daemon keeps the logs after the sandbox stops,
    and removes them with the sandbox. It keeps only the last output, up
    to 12 MiB for the agent and 3 MiB for the helper.

    The agent output has the text of the terminal, with no control
    characters and no terminal commands. A line that the agent writes again
    and again, for example a progress bar, is there one time. The last
    entries are the lines that are on the terminal now.

    The agent output is untrusted data of the sandbox. It can have what the
    user typed and what the agent showed, so the route needs the scope
    `run`.

    Args:
        id (str):
        source (SandboxLogSource | Unset): `agent`: the output of the agent session. `helper`: the
            log of the
            helper process, which runs the sandbox on the host.
        tail (int | Unset):
        follow (bool | Unset):  Default: False.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | str
    """

    return (
        await asyncio_detailed(
            id=id,
            client=client,
            source=source,
            tail=tail,
            follow=follow,
        )
    ).parsed
