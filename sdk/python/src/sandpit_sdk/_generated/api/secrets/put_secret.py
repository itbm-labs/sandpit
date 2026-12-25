from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx2

from ...client import AuthenticatedClient, Client
from ...models.error import Error
from ...models.secret import Secret
from ...models.secret_value import SecretValue
from ...types import UNSET, Response, Unset


def _get_kwargs(
    scope: str,
    name: str,
    *,
    body: SecretValue,
    dry_run: bool | Unset = False,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}

    params: dict[str, Any] = {}

    params["dry_run"] = dry_run

    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}

    _kwargs: dict[str, Any] = {
        "method": "put",
        "url": "/v1/secrets/{scope}/{name}".format(
            scope=quote(str(scope), safe=""),
            name=quote(str(name), safe=""),
        ),
        "params": params,
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Error | Secret:
    if response.status_code == 200:
        response_200 = Secret.from_dict(response.json())

        return response_200

    response_default = Error.from_dict(response.json())

    return response_default


def _build_response(*, client: AuthenticatedClient | Client, response: httpx2.Response) -> Response[Error | Secret]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    scope: str,
    name: str,
    *,
    client: AuthenticatedClient | Client,
    body: SecretValue,
    dry_run: bool | Unset = False,
) -> Response[Error | Secret]:
    """Set a secret. The daemon puts the value in the keychain.

     For a built-in service, send only `value`.

    The daemon gives a credential that is new for a running sandbox to
    the sandbox. `sandboxes` in the answer tells which sandboxes use the
    secret, and if you must start the agent or the sandbox again.

    For a custom secret, send `custom` with the value. `custom` sets the
    hosts that get the value, the places of a request where the value
    goes, and the guest variables that hold the placeholder. A PUT with
    `custom` makes the definition or replaces it. The value of a custom
    secret must have at least 8 bytes.

    A PUT to a custom name without `custom` changes only the value of the
    definition that exists. If there is no definition, the daemon stores
    a kit secret when a kit credential uses the name: in the scope of a
    sandbox, a kit credential of that sandbox; in the global scope, a
    kit credential of a sandbox or of a kit on the host. A kit secret
    has no host and no guest variable, and its value must have at least
    8 bytes. Only the kit credential with this name sends the value.
    Else the answer is `invalid_argument` with the hint
    `sandpit secret set-custom`.

    The daemon checks the format of a value for a built-in service. When
    the value does not look like a value of the service, the answer has
    `warnings`. The daemon stores the value also with a warning.

    Args:
        scope (str):
        name (str):
        dry_run (bool | Unset):  Default: False.
        body (SecretValue):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | Secret]
    """

    kwargs = _get_kwargs(
        scope=scope,
        name=name,
        body=body,
        dry_run=dry_run,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    scope: str,
    name: str,
    *,
    client: AuthenticatedClient | Client,
    body: SecretValue,
    dry_run: bool | Unset = False,
) -> Error | Secret | None:
    """Set a secret. The daemon puts the value in the keychain.

     For a built-in service, send only `value`.

    The daemon gives a credential that is new for a running sandbox to
    the sandbox. `sandboxes` in the answer tells which sandboxes use the
    secret, and if you must start the agent or the sandbox again.

    For a custom secret, send `custom` with the value. `custom` sets the
    hosts that get the value, the places of a request where the value
    goes, and the guest variables that hold the placeholder. A PUT with
    `custom` makes the definition or replaces it. The value of a custom
    secret must have at least 8 bytes.

    A PUT to a custom name without `custom` changes only the value of the
    definition that exists. If there is no definition, the daemon stores
    a kit secret when a kit credential uses the name: in the scope of a
    sandbox, a kit credential of that sandbox; in the global scope, a
    kit credential of a sandbox or of a kit on the host. A kit secret
    has no host and no guest variable, and its value must have at least
    8 bytes. Only the kit credential with this name sends the value.
    Else the answer is `invalid_argument` with the hint
    `sandpit secret set-custom`.

    The daemon checks the format of a value for a built-in service. When
    the value does not look like a value of the service, the answer has
    `warnings`. The daemon stores the value also with a warning.

    Args:
        scope (str):
        name (str):
        dry_run (bool | Unset):  Default: False.
        body (SecretValue):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | Secret
    """

    return sync_detailed(
        scope=scope,
        name=name,
        client=client,
        body=body,
        dry_run=dry_run,
    ).parsed


async def asyncio_detailed(
    scope: str,
    name: str,
    *,
    client: AuthenticatedClient | Client,
    body: SecretValue,
    dry_run: bool | Unset = False,
) -> Response[Error | Secret]:
    """Set a secret. The daemon puts the value in the keychain.

     For a built-in service, send only `value`.

    The daemon gives a credential that is new for a running sandbox to
    the sandbox. `sandboxes` in the answer tells which sandboxes use the
    secret, and if you must start the agent or the sandbox again.

    For a custom secret, send `custom` with the value. `custom` sets the
    hosts that get the value, the places of a request where the value
    goes, and the guest variables that hold the placeholder. A PUT with
    `custom` makes the definition or replaces it. The value of a custom
    secret must have at least 8 bytes.

    A PUT to a custom name without `custom` changes only the value of the
    definition that exists. If there is no definition, the daemon stores
    a kit secret when a kit credential uses the name: in the scope of a
    sandbox, a kit credential of that sandbox; in the global scope, a
    kit credential of a sandbox or of a kit on the host. A kit secret
    has no host and no guest variable, and its value must have at least
    8 bytes. Only the kit credential with this name sends the value.
    Else the answer is `invalid_argument` with the hint
    `sandpit secret set-custom`.

    The daemon checks the format of a value for a built-in service. When
    the value does not look like a value of the service, the answer has
    `warnings`. The daemon stores the value also with a warning.

    Args:
        scope (str):
        name (str):
        dry_run (bool | Unset):  Default: False.
        body (SecretValue):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Error | Secret]
    """

    kwargs = _get_kwargs(
        scope=scope,
        name=name,
        body=body,
        dry_run=dry_run,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    scope: str,
    name: str,
    *,
    client: AuthenticatedClient | Client,
    body: SecretValue,
    dry_run: bool | Unset = False,
) -> Error | Secret | None:
    """Set a secret. The daemon puts the value in the keychain.

     For a built-in service, send only `value`.

    The daemon gives a credential that is new for a running sandbox to
    the sandbox. `sandboxes` in the answer tells which sandboxes use the
    secret, and if you must start the agent or the sandbox again.

    For a custom secret, send `custom` with the value. `custom` sets the
    hosts that get the value, the places of a request where the value
    goes, and the guest variables that hold the placeholder. A PUT with
    `custom` makes the definition or replaces it. The value of a custom
    secret must have at least 8 bytes.

    A PUT to a custom name without `custom` changes only the value of the
    definition that exists. If there is no definition, the daemon stores
    a kit secret when a kit credential uses the name: in the scope of a
    sandbox, a kit credential of that sandbox; in the global scope, a
    kit credential of a sandbox or of a kit on the host. A kit secret
    has no host and no guest variable, and its value must have at least
    8 bytes. Only the kit credential with this name sends the value.
    Else the answer is `invalid_argument` with the hint
    `sandpit secret set-custom`.

    The daemon checks the format of a value for a built-in service. When
    the value does not look like a value of the service, the answer has
    `warnings`. The daemon stores the value also with a warning.

    Args:
        scope (str):
        name (str):
        dry_run (bool | Unset):  Default: False.
        body (SecretValue):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx2.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Error | Secret
    """

    return (
        await asyncio_detailed(
            scope=scope,
            name=name,
            client=client,
            body=body,
            dry_run=dry_run,
        )
    ).parsed
