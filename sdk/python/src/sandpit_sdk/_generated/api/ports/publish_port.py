from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...models.port import Port
from ...types import Response


def _get_kwargs(
    id: str,
    *,
    body: Port,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/sandboxes/{id}/ports".format(
            id=quote(str(id), safe=""),
        ),
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Error | Port:
    if response.status_code == 201:
        response_201 = Port.from_dict(response.json())

        return response_201

    if response.status_code == 400:
        response_400 = Error.from_dict(response.json())

        return response_400

    if response.status_code == 403:
        response_403 = Error.from_dict(response.json())

        return response_403

    if response.status_code == 404:
        response_404 = Error.from_dict(response.json())

        return response_404

    if response.status_code == 409:
        response_409 = Error.from_dict(response.json())

        return response_409

    response_default = Error.from_dict(response.json())

    return response_default


def _build_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Response[Error | Port]:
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
    body: Port,
) -> Response[Error | Port]:
    """Publish a guest port on the host.

     Publishes a TCP port of the guest on a host address. The default host
    address is `127.0.0.1`. The daemon carries each connection over the
    guest agent channel, so the port needs no network rule.

    The daemon keeps the record. When the sandbox runs, the daemon opens
    the host port at once. When the sandbox is stopped, the daemon opens
    the host port at the next start.

    With `host_port` 0, the daemon selects a free host port: the number
    of the guest port when it is free, else a port from the system. The
    answer has the host port. The daemon keeps it in the record, so the
    host port stays the same when the sandbox or the daemon starts again.
    When the guest port already has a record with the same host address,
    the answer is that record.

    A publish that is identical to a record gives `201` and the record
    again. If the port of that record has the state `failed`, the daemon
    tries to open it again. The daemon ignores the read-only fields in the
    request.

    With a token that has the scope `run`, only a loopback `host_ip` is
    accepted.

    Args:
        id (str):
        body (Port): A guest port that the daemon publishes on a host address. The fields
            that are read-only come only in answers.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | Port]
    """

    kwargs = _get_kwargs(
        id=id,
        body=body,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    body: Port,
) -> Error | Port | None:
    """Publish a guest port on the host.

     Publishes a TCP port of the guest on a host address. The default host
    address is `127.0.0.1`. The daemon carries each connection over the
    guest agent channel, so the port needs no network rule.

    The daemon keeps the record. When the sandbox runs, the daemon opens
    the host port at once. When the sandbox is stopped, the daemon opens
    the host port at the next start.

    With `host_port` 0, the daemon selects a free host port: the number
    of the guest port when it is free, else a port from the system. The
    answer has the host port. The daemon keeps it in the record, so the
    host port stays the same when the sandbox or the daemon starts again.
    When the guest port already has a record with the same host address,
    the answer is that record.

    A publish that is identical to a record gives `201` and the record
    again. If the port of that record has the state `failed`, the daemon
    tries to open it again. The daemon ignores the read-only fields in the
    request.

    With a token that has the scope `run`, only a loopback `host_ip` is
    accepted.

    Args:
        id (str):
        body (Port): A guest port that the daemon publishes on a host address. The fields
            that are read-only come only in answers.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | Port
    """

    return sync_detailed(
        id=id,
        client=client,
        body=body,
    ).parsed


async def asyncio_detailed(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    body: Port,
) -> Response[Error | Port]:
    """Publish a guest port on the host.

     Publishes a TCP port of the guest on a host address. The default host
    address is `127.0.0.1`. The daemon carries each connection over the
    guest agent channel, so the port needs no network rule.

    The daemon keeps the record. When the sandbox runs, the daemon opens
    the host port at once. When the sandbox is stopped, the daemon opens
    the host port at the next start.

    With `host_port` 0, the daemon selects a free host port: the number
    of the guest port when it is free, else a port from the system. The
    answer has the host port. The daemon keeps it in the record, so the
    host port stays the same when the sandbox or the daemon starts again.
    When the guest port already has a record with the same host address,
    the answer is that record.

    A publish that is identical to a record gives `201` and the record
    again. If the port of that record has the state `failed`, the daemon
    tries to open it again. The daemon ignores the read-only fields in the
    request.

    With a token that has the scope `run`, only a loopback `host_ip` is
    accepted.

    Args:
        id (str):
        body (Port): A guest port that the daemon publishes on a host address. The fields
            that are read-only come only in answers.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | Port]
    """

    kwargs = _get_kwargs(
        id=id,
        body=body,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    body: Port,
) -> Error | Port | None:
    """Publish a guest port on the host.

     Publishes a TCP port of the guest on a host address. The default host
    address is `127.0.0.1`. The daemon carries each connection over the
    guest agent channel, so the port needs no network rule.

    The daemon keeps the record. When the sandbox runs, the daemon opens
    the host port at once. When the sandbox is stopped, the daemon opens
    the host port at the next start.

    With `host_port` 0, the daemon selects a free host port: the number
    of the guest port when it is free, else a port from the system. The
    answer has the host port. The daemon keeps it in the record, so the
    host port stays the same when the sandbox or the daemon starts again.
    When the guest port already has a record with the same host address,
    the answer is that record.

    A publish that is identical to a record gives `201` and the record
    again. If the port of that record has the state `failed`, the daemon
    tries to open it again. The daemon ignores the read-only fields in the
    request.

    With a token that has the scope `run`, only a loopback `host_ip` is
    accepted.

    Args:
        id (str):
        body (Port): A guest port that the daemon publishes on a host address. The fields
            that are read-only come only in answers.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | Port
    """

    return (
        await asyncio_detailed(
            id=id,
            client=client,
            body=body,
        )
    ).parsed
