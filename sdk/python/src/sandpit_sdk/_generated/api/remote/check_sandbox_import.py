from http import HTTPStatus
from typing import Any

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...models.sandbox_import_check import SandboxImportCheck
from ...models.sandbox_import_plan import SandboxImportPlan
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    body: SandboxImportCheck,
    idempotency_key: str | Unset = UNSET,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/sandboxes/import/check",
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Error | SandboxImportPlan:
    if response.status_code == 200:
        response_200 = SandboxImportPlan.from_dict(response.json())

        return response_200

    response_default = Error.from_dict(response.json())

    return response_default


def _build_response(
    *, client: AuthenticatedClient | Client, response: httpx2.Response
) -> Response[Error | SandboxImportPlan]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: SandboxImportCheck,
    idempotency_key: str | Unset = UNSET,
) -> Response[Error | SandboxImportPlan]:
    """Check if this daemon can import a sandbox.

     Checks a move manifest against this daemon and tells what an import
    would do. It changes nothing. Each problem of the answer stops the
    import.

    Args:
        idempotency_key (str | Unset):
        body (SandboxImportCheck):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | SandboxImportPlan]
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
    body: SandboxImportCheck,
    idempotency_key: str | Unset = UNSET,
) -> Error | SandboxImportPlan | None:
    """Check if this daemon can import a sandbox.

     Checks a move manifest against this daemon and tells what an import
    would do. It changes nothing. Each problem of the answer stops the
    import.

    Args:
        idempotency_key (str | Unset):
        body (SandboxImportCheck):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | SandboxImportPlan
    """

    return sync_detailed(
        client=client,
        body=body,
        idempotency_key=idempotency_key,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: SandboxImportCheck,
    idempotency_key: str | Unset = UNSET,
) -> Response[Error | SandboxImportPlan]:
    """Check if this daemon can import a sandbox.

     Checks a move manifest against this daemon and tells what an import
    would do. It changes nothing. Each problem of the answer stops the
    import.

    Args:
        idempotency_key (str | Unset):
        body (SandboxImportCheck):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | SandboxImportPlan]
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
    body: SandboxImportCheck,
    idempotency_key: str | Unset = UNSET,
) -> Error | SandboxImportPlan | None:
    """Check if this daemon can import a sandbox.

     Checks a move manifest against this daemon and tells what an import
    would do. It changes nothing. Each problem of the answer stops the
    import.

    Args:
        idempotency_key (str | Unset):
        body (SandboxImportCheck):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | SandboxImportPlan
    """

    return (
        await asyncio_detailed(
            client=client,
            body=body,
            idempotency_key=idempotency_key,
        )
    ).parsed
