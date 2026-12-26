from http import HTTPStatus
from io import BytesIO
from typing import Any

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...models.get_daemon_profile_kind import GetDaemonProfileKind
from ...types import UNSET, File, Response, Unset


def _get_kwargs(
    *,
    kind: GetDaemonProfileKind | Unset = GetDaemonProfileKind.PROFILE_CPU,
    seconds: int | Unset = 30,
) -> dict[str, Any]:

    params: dict[str, Any] = {}

    json_kind: str | Unset = UNSET
    if not isinstance(kind, Unset):
        json_kind = kind.value

    params["kind"] = json_kind

    params["seconds"] = seconds

    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/system/profile",
        "params": params,
    }

    return _kwargs


def _parse_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Error | File:
    if response.status_code == 200:
        response_200 = File(payload=BytesIO(response.content))

        return response_200

    response_default = Error.from_dict(response.json())

    return response_default


def _build_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Response[Error | File]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    kind: GetDaemonProfileKind | Unset = GetDaemonProfileKind.PROFILE_CPU,
    seconds: int | Unset = 30,
) -> Response[Error | File]:
    """Record a performance profile of the daemon.

     Records a profile of the daemon process in the format of the Go tool
    `pprof`. The profile has names of functions of the daemon, and
    counts. It has no secrets, no names of sandboxes and no data of
    users.

    Only the local socket has this operation. On the remote socket, on
    the TLS listener and on the HTTP listener, the answer is
    `forbidden`. While the daemon records a CPU profile, another one gives `conflict`.

    Args:
        kind (GetDaemonProfileKind | Unset):  Default: GetDaemonProfileKind.PROFILE_CPU.
        seconds (int | Unset):  Default: 30.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | File]
    """

    kwargs = _get_kwargs(
        kind=kind,
        seconds=seconds,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    *,
    client: AuthenticatedClient | Client,
    kind: GetDaemonProfileKind | Unset = GetDaemonProfileKind.PROFILE_CPU,
    seconds: int | Unset = 30,
) -> Error | File | None:
    """Record a performance profile of the daemon.

     Records a profile of the daemon process in the format of the Go tool
    `pprof`. The profile has names of functions of the daemon, and
    counts. It has no secrets, no names of sandboxes and no data of
    users.

    Only the local socket has this operation. On the remote socket, on
    the TLS listener and on the HTTP listener, the answer is
    `forbidden`. While the daemon records a CPU profile, another one gives `conflict`.

    Args:
        kind (GetDaemonProfileKind | Unset):  Default: GetDaemonProfileKind.PROFILE_CPU.
        seconds (int | Unset):  Default: 30.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | File
    """

    return sync_detailed(
        client=client,
        kind=kind,
        seconds=seconds,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    kind: GetDaemonProfileKind | Unset = GetDaemonProfileKind.PROFILE_CPU,
    seconds: int | Unset = 30,
) -> Response[Error | File]:
    """Record a performance profile of the daemon.

     Records a profile of the daemon process in the format of the Go tool
    `pprof`. The profile has names of functions of the daemon, and
    counts. It has no secrets, no names of sandboxes and no data of
    users.

    Only the local socket has this operation. On the remote socket, on
    the TLS listener and on the HTTP listener, the answer is
    `forbidden`. While the daemon records a CPU profile, another one gives `conflict`.

    Args:
        kind (GetDaemonProfileKind | Unset):  Default: GetDaemonProfileKind.PROFILE_CPU.
        seconds (int | Unset):  Default: 30.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | File]
    """

    kwargs = _get_kwargs(
        kind=kind,
        seconds=seconds,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    kind: GetDaemonProfileKind | Unset = GetDaemonProfileKind.PROFILE_CPU,
    seconds: int | Unset = 30,
) -> Error | File | None:
    """Record a performance profile of the daemon.

     Records a profile of the daemon process in the format of the Go tool
    `pprof`. The profile has names of functions of the daemon, and
    counts. It has no secrets, no names of sandboxes and no data of
    users.

    Only the local socket has this operation. On the remote socket, on
    the TLS listener and on the HTTP listener, the answer is
    `forbidden`. While the daemon records a CPU profile, another one gives `conflict`.

    Args:
        kind (GetDaemonProfileKind | Unset):  Default: GetDaemonProfileKind.PROFILE_CPU.
        seconds (int | Unset):  Default: 30.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | File
    """

    return (
        await asyncio_detailed(
            client=client,
            kind=kind,
            seconds=seconds,
        )
    ).parsed
