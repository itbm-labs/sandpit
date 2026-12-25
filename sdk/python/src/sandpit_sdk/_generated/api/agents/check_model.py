from http import HTTPStatus
from typing import Any

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...models.model_check import ModelCheck
from ...models.model_check_result import ModelCheckResult
from ...types import Response


def _get_kwargs(
    *,
    body: ModelCheck,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/models/check",
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Error | ModelCheckResult:
    if response.status_code == 200:
        response_200 = ModelCheckResult.from_dict(response.json())

        return response_200

    response_default = Error.from_dict(response.json())

    return response_default


def _build_response(
    *, client: AuthenticatedClient | Client, response: httpx2.Response
) -> Response[Error | ModelCheckResult]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: ModelCheck,
) -> Response[Error | ModelCheckResult]:
    """Check a model server for an agent.

     Does the check of `createSandbox` for the model server of a new
    sandbox, and makes no sandbox. The answer has the server and the
    model that the sandbox gets, and the models of the server.

    The error is the error of the create: `unavailable` when the server
    does not answer, and `invalid_argument` when it does not have the
    model or when the agent cannot use it. The message names the server
    and the model. As for `createSandbox`, a server that is not
    OpenRouter with its usual URL needs a token with the scope `admin`.

    Args:
        body (ModelCheck):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | ModelCheckResult]
    """

    kwargs = _get_kwargs(
        body=body,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    *,
    client: AuthenticatedClient | Client,
    body: ModelCheck,
) -> Error | ModelCheckResult | None:
    """Check a model server for an agent.

     Does the check of `createSandbox` for the model server of a new
    sandbox, and makes no sandbox. The answer has the server and the
    model that the sandbox gets, and the models of the server.

    The error is the error of the create: `unavailable` when the server
    does not answer, and `invalid_argument` when it does not have the
    model or when the agent cannot use it. The message names the server
    and the model. As for `createSandbox`, a server that is not
    OpenRouter with its usual URL needs a token with the scope `admin`.

    Args:
        body (ModelCheck):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | ModelCheckResult
    """

    return sync_detailed(
        client=client,
        body=body,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: ModelCheck,
) -> Response[Error | ModelCheckResult]:
    """Check a model server for an agent.

     Does the check of `createSandbox` for the model server of a new
    sandbox, and makes no sandbox. The answer has the server and the
    model that the sandbox gets, and the models of the server.

    The error is the error of the create: `unavailable` when the server
    does not answer, and `invalid_argument` when it does not have the
    model or when the agent cannot use it. The message names the server
    and the model. As for `createSandbox`, a server that is not
    OpenRouter with its usual URL needs a token with the scope `admin`.

    Args:
        body (ModelCheck):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | ModelCheckResult]
    """

    kwargs = _get_kwargs(
        body=body,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    body: ModelCheck,
) -> Error | ModelCheckResult | None:
    """Check a model server for an agent.

     Does the check of `createSandbox` for the model server of a new
    sandbox, and makes no sandbox. The answer has the server and the
    model that the sandbox gets, and the models of the server.

    The error is the error of the create: `unavailable` when the server
    does not answer, and `invalid_argument` when it does not have the
    model or when the agent cannot use it. The message names the server
    and the model. As for `createSandbox`, a server that is not
    OpenRouter with its usual URL needs a token with the scope `admin`.

    Args:
        body (ModelCheck):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | ModelCheckResult
    """

    return (
        await asyncio_detailed(
            client=client,
            body=body,
        )
    ).parsed
