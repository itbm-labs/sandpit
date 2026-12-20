from http import HTTPStatus
from typing import Any

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...models.operation import Operation
from ...models.template_save import TemplateSave
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    body: TemplateSave,
    idempotency_key: str | Unset = UNSET,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/templates/save",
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
    body: TemplateSave,
    idempotency_key: str | Unset = UNSET,
) -> Response[Error | Operation]:
    """Save a sandbox as a template.

     Makes a new template from a sandbox: the template of the sandbox,
    plus one layer with the changes of the sandbox to its file system.
    The layer does not have the files of Sandpit, the agent credentials
    or the workspace (unless `include_workspace` is true). The daemon
    refuses the save when the layer holds a secret value or a
    placeholder.

    A running sandbox gives `conflict`, unless `stop` is true. With
    `stop`, the daemon stops the sandbox first and starts it again after
    the save. The operation has the kind `template.save`, and its
    `template` field has the new template when it ends.

    Args:
        idempotency_key (str | Unset):
        body (TemplateSave):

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
    body: TemplateSave,
    idempotency_key: str | Unset = UNSET,
) -> Error | Operation | None:
    """Save a sandbox as a template.

     Makes a new template from a sandbox: the template of the sandbox,
    plus one layer with the changes of the sandbox to its file system.
    The layer does not have the files of Sandpit, the agent credentials
    or the workspace (unless `include_workspace` is true). The daemon
    refuses the save when the layer holds a secret value or a
    placeholder.

    A running sandbox gives `conflict`, unless `stop` is true. With
    `stop`, the daemon stops the sandbox first and starts it again after
    the save. The operation has the kind `template.save`, and its
    `template` field has the new template when it ends.

    Args:
        idempotency_key (str | Unset):
        body (TemplateSave):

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
    body: TemplateSave,
    idempotency_key: str | Unset = UNSET,
) -> Response[Error | Operation]:
    """Save a sandbox as a template.

     Makes a new template from a sandbox: the template of the sandbox,
    plus one layer with the changes of the sandbox to its file system.
    The layer does not have the files of Sandpit, the agent credentials
    or the workspace (unless `include_workspace` is true). The daemon
    refuses the save when the layer holds a secret value or a
    placeholder.

    A running sandbox gives `conflict`, unless `stop` is true. With
    `stop`, the daemon stops the sandbox first and starts it again after
    the save. The operation has the kind `template.save`, and its
    `template` field has the new template when it ends.

    Args:
        idempotency_key (str | Unset):
        body (TemplateSave):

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
    body: TemplateSave,
    idempotency_key: str | Unset = UNSET,
) -> Error | Operation | None:
    """Save a sandbox as a template.

     Makes a new template from a sandbox: the template of the sandbox,
    plus one layer with the changes of the sandbox to its file system.
    The layer does not have the files of Sandpit, the agent credentials
    or the workspace (unless `include_workspace` is true). The daemon
    refuses the save when the layer holds a secret value or a
    placeholder.

    A running sandbox gives `conflict`, unless `stop` is true. With
    `stop`, the daemon stops the sandbox first and starts it again after
    the save. The operation has the kind `template.save`, and its
    `template` field has the new template when it ends.

    Args:
        idempotency_key (str | Unset):
        body (TemplateSave):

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
