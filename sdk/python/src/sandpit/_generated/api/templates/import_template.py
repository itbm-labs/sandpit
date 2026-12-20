from http import HTTPStatus
from typing import Any

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...models.import_template_format import ImportTemplateFormat
from ...models.operation import Operation
from ...types import UNSET, File, Response, Unset


def _get_kwargs(
    *,
    body: File,
    format_: ImportTemplateFormat,
    tag: str | Unset = UNSET,
    idempotency_key: str | Unset = UNSET,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    params: dict[str, Any] = {}

    json_format_ = format_.value
    params["format"] = json_format_

    params["tag"] = tag

    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/templates/import",
        "params": params,
    }

    _kwargs["content"] = body.payload
    headers["Content-Type"] = "application/x-tar"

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
    body: File,
    format_: ImportTemplateFormat,
    tag: str | Unset = UNSET,
    idempotency_key: str | Unset = UNSET,
) -> Response[Error | Operation]:
    """Import a template image from a tar stream.

     Reads an image as a tar stream and keeps it as a template. The
    stream is untrusted data: the daemon checks each digest and size.
    The operation has the kind `template.import`, and it can be
    cancelled.

    Args:
        format_ (ImportTemplateFormat):
        tag (str | Unset):
        idempotency_key (str | Unset):
        body (File):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | Operation]
    """

    kwargs = _get_kwargs(
        body=body,
        format_=format_,
        tag=tag,
        idempotency_key=idempotency_key,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    *,
    client: AuthenticatedClient | Client,
    body: File,
    format_: ImportTemplateFormat,
    tag: str | Unset = UNSET,
    idempotency_key: str | Unset = UNSET,
) -> Error | Operation | None:
    """Import a template image from a tar stream.

     Reads an image as a tar stream and keeps it as a template. The
    stream is untrusted data: the daemon checks each digest and size.
    The operation has the kind `template.import`, and it can be
    cancelled.

    Args:
        format_ (ImportTemplateFormat):
        tag (str | Unset):
        idempotency_key (str | Unset):
        body (File):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | Operation
    """

    return sync_detailed(
        client=client,
        body=body,
        format_=format_,
        tag=tag,
        idempotency_key=idempotency_key,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: File,
    format_: ImportTemplateFormat,
    tag: str | Unset = UNSET,
    idempotency_key: str | Unset = UNSET,
) -> Response[Error | Operation]:
    """Import a template image from a tar stream.

     Reads an image as a tar stream and keeps it as a template. The
    stream is untrusted data: the daemon checks each digest and size.
    The operation has the kind `template.import`, and it can be
    cancelled.

    Args:
        format_ (ImportTemplateFormat):
        tag (str | Unset):
        idempotency_key (str | Unset):
        body (File):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | Operation]
    """

    kwargs = _get_kwargs(
        body=body,
        format_=format_,
        tag=tag,
        idempotency_key=idempotency_key,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    body: File,
    format_: ImportTemplateFormat,
    tag: str | Unset = UNSET,
    idempotency_key: str | Unset = UNSET,
) -> Error | Operation | None:
    """Import a template image from a tar stream.

     Reads an image as a tar stream and keeps it as a template. The
    stream is untrusted data: the daemon checks each digest and size.
    The operation has the kind `template.import`, and it can be
    cancelled.

    Args:
        format_ (ImportTemplateFormat):
        tag (str | Unset):
        idempotency_key (str | Unset):
        body (File):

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
            format_=format_,
            tag=tag,
            idempotency_key=idempotency_key,
        )
    ).parsed
