from http import HTTPStatus
from typing import Any

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...models.operation import Operation
from ...models.template_pull import TemplatePull
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    body: TemplatePull,
    idempotency_key: str | Unset = UNSET,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/templates/pull",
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
    *,
    client: AuthenticatedClient | Client,
    body: TemplatePull,
    idempotency_key: str | Unset = UNSET,
) -> Response[Error | Operation]:
    """Pull a template image.

     Pulls a template image. With a token that has the scope `run`, only
    a registry reference is accepted. An `oci-layout:` or
    `docker-archive:` path on the daemon host needs the scope `admin`.

    The name of an official agent template
    (`sandpit.invalid/NAME:HASH`) is not in a registry. The daemon
    makes this template: it downloads the base image and the files of
    the agent from the vendor. Each pull of the name looks for a new
    base image. A create that needs the template makes it too. The
    daemon makes only the names of its own version, on the base image
    in its settings and on the base templates.

    The short names `slim`, `docker` and `full` are the base templates
    of Sandpit, when the daemon has the function `base-templates`.

    With `agent`, the daemon makes the official template of that agent
    again, on the newest base image. The template has the version of the
    agent that the settings select, so a new sandbox uses it. When the
    settings select another version than the pinned one, the daemon can
    ask the vendor of the agent for it first.

    Args:
        idempotency_key (str | Unset):
        body (TemplatePull):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | Operation]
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
    body: TemplatePull,
    idempotency_key: str | Unset = UNSET,
) -> Error | Operation | None:
    """Pull a template image.

     Pulls a template image. With a token that has the scope `run`, only
    a registry reference is accepted. An `oci-layout:` or
    `docker-archive:` path on the daemon host needs the scope `admin`.

    The name of an official agent template
    (`sandpit.invalid/NAME:HASH`) is not in a registry. The daemon
    makes this template: it downloads the base image and the files of
    the agent from the vendor. Each pull of the name looks for a new
    base image. A create that needs the template makes it too. The
    daemon makes only the names of its own version, on the base image
    in its settings and on the base templates.

    The short names `slim`, `docker` and `full` are the base templates
    of Sandpit, when the daemon has the function `base-templates`.

    With `agent`, the daemon makes the official template of that agent
    again, on the newest base image. The template has the version of the
    agent that the settings select, so a new sandbox uses it. When the
    settings select another version than the pinned one, the daemon can
    ask the vendor of the agent for it first.

    Args:
        idempotency_key (str | Unset):
        body (TemplatePull):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | Operation
    """

    return sync_detailed(
        client=client,
        body=body,
        idempotency_key=idempotency_key,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: TemplatePull,
    idempotency_key: str | Unset = UNSET,
) -> Response[Error | Operation]:
    """Pull a template image.

     Pulls a template image. With a token that has the scope `run`, only
    a registry reference is accepted. An `oci-layout:` or
    `docker-archive:` path on the daemon host needs the scope `admin`.

    The name of an official agent template
    (`sandpit.invalid/NAME:HASH`) is not in a registry. The daemon
    makes this template: it downloads the base image and the files of
    the agent from the vendor. Each pull of the name looks for a new
    base image. A create that needs the template makes it too. The
    daemon makes only the names of its own version, on the base image
    in its settings and on the base templates.

    The short names `slim`, `docker` and `full` are the base templates
    of Sandpit, when the daemon has the function `base-templates`.

    With `agent`, the daemon makes the official template of that agent
    again, on the newest base image. The template has the version of the
    agent that the settings select, so a new sandbox uses it. When the
    settings select another version than the pinned one, the daemon can
    ask the vendor of the agent for it first.

    Args:
        idempotency_key (str | Unset):
        body (TemplatePull):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | Operation]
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
    body: TemplatePull,
    idempotency_key: str | Unset = UNSET,
) -> Error | Operation | None:
    """Pull a template image.

     Pulls a template image. With a token that has the scope `run`, only
    a registry reference is accepted. An `oci-layout:` or
    `docker-archive:` path on the daemon host needs the scope `admin`.

    The name of an official agent template
    (`sandpit.invalid/NAME:HASH`) is not in a registry. The daemon
    makes this template: it downloads the base image and the files of
    the agent from the vendor. Each pull of the name looks for a new
    base image. A create that needs the template makes it too. The
    daemon makes only the names of its own version, on the base image
    in its settings and on the base templates.

    The short names `slim`, `docker` and `full` are the base templates
    of Sandpit, when the daemon has the function `base-templates`.

    With `agent`, the daemon makes the official template of that agent
    again, on the newest base image. The template has the version of the
    agent that the settings select, so a new sandbox uses it. When the
    settings select another version than the pinned one, the daemon can
    ask the vendor of the agent for it first.

    Args:
        idempotency_key (str | Unset):
        body (TemplatePull):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | Operation
    """

    return (
        await asyncio_detailed(
            client=client,
            body=body,
            idempotency_key=idempotency_key,
        )
    ).parsed
