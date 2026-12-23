from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.mcp_forward import McpForward
from ..models.mcp_server_auth_state import McpServerAuthState
from ..models.mcp_server_source import McpServerSource
from ..models.mcp_transport import McpTransport
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.mcp_auth import McpAuth
    from ..models.mcp_server_spec_env import McpServerSpecEnv
    from ..models.mcp_server_spec_headers import McpServerSpecHeaders
    from ..models.mcp_server_spec_secrets import McpServerSpecSecrets
    from ..models.resources import Resources


T = TypeVar("T", bound="McpServer")


@_attrs_define
class McpServer:
    """An MCP server definition and the fields that the daemon sets.

    Attributes:
        transport (McpTransport): `http`: Streamable HTTP. `sse`: the old HTTP with server-sent events. `stdio`: a local
            program in a helper sandbox.
        source (McpServerSource): Where an MCP server definition comes from. `user`: from the CLI, the
            API or the desktop app. `env`: from an environment file (`sandpit
            env up`). A put with no source gives the source `user`. A
            definition with the source `env` must have a sandbox scope. It is
            not approved at once, and it keeps its approval only when a put does
            not change it.
        name (str):
        scope (str): `global`, or the name of a sandbox.
        approved (bool):
        auth_state (McpServerAuthState): `none`: no authentication. `secret`: the secret exists. `missing`: the secret
            does not exist. `oauth`: the OAuth tokens work. `login_needed`: sign in with `startMcpLogin`. `login_expired`:
            the tokens do not work any more.
        url (str | Unset): The URL of a remote server: `https`, or `http` to an IP address.
        headers (McpServerSpecHeaders | Unset): Header values that are not secret. `Authorization` and `Cookie` are
            refused.
        auth (McpAuth | Unset): How the gateway authenticates to a remote MCP server. The guest never gets the secret.
        command (list[str] | Unset): The program and its arguments for a `stdio` server. The daemon never uses a shell.
        image (str | Unset): The template of the helper sandbox. The default is `templates.base_image`.
        env (McpServerSpecEnv | Unset): Environment variables of a `stdio` server. Names of credential variables are
            refused.
        secrets (McpServerSpecSecrets | Unset): Environment variables of a `stdio` server that get a secret, as variable
            name to secret name.
        network_allow (list[str] | Unset): The hosts that the helper sandbox of a `stdio` server can connect to.
        resources (Resources | Unset):
        tools_allow (list[str] | Unset): Glob patterns of the tools that agents can use. The default is all tools.
        tools_deny (list[str] | Unset): Glob patterns of the tools that agents cannot use. A deny wins over an allow.
        tool_prefix (str | Unset): A prefix that the gateway adds to each tool name.
        timeout_seconds (int | Unset): The time limit of a tool call. 0 means the setting `mcp.call_timeout`.
        agents (list[str] | Unset): The agents that get the server. Empty means all agents.
        enabled (bool | Unset):  Default: True.
        forward (list[McpForward] | Unset): The server-to-client requests that the gateway passes to the guest. Empty
            means none.
        created_at (datetime.datetime | Unset):
    """

    transport: McpTransport
    source: McpServerSource
    name: str
    scope: str
    approved: bool
    auth_state: McpServerAuthState
    url: str | Unset = UNSET
    headers: McpServerSpecHeaders | Unset = UNSET
    auth: McpAuth | Unset = UNSET
    command: list[str] | Unset = UNSET
    image: str | Unset = UNSET
    env: McpServerSpecEnv | Unset = UNSET
    secrets: McpServerSpecSecrets | Unset = UNSET
    network_allow: list[str] | Unset = UNSET
    resources: Resources | Unset = UNSET
    tools_allow: list[str] | Unset = UNSET
    tools_deny: list[str] | Unset = UNSET
    tool_prefix: str | Unset = UNSET
    timeout_seconds: int | Unset = UNSET
    agents: list[str] | Unset = UNSET
    enabled: bool | Unset = True
    forward: list[McpForward] | Unset = UNSET
    created_at: datetime.datetime | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        transport = self.transport.value

        source = self.source.value

        name = self.name

        scope = self.scope

        approved = self.approved

        auth_state = self.auth_state.value

        url = self.url

        headers: dict[str, Any] | Unset = UNSET
        if not isinstance(self.headers, Unset):
            headers = self.headers.to_dict()

        auth: dict[str, Any] | Unset = UNSET
        if not isinstance(self.auth, Unset):
            auth = self.auth.to_dict()

        command: list[str] | Unset = UNSET
        if not isinstance(self.command, Unset):
            command = self.command

        image = self.image

        env: dict[str, Any] | Unset = UNSET
        if not isinstance(self.env, Unset):
            env = self.env.to_dict()

        secrets: dict[str, Any] | Unset = UNSET
        if not isinstance(self.secrets, Unset):
            secrets = self.secrets.to_dict()

        network_allow: list[str] | Unset = UNSET
        if not isinstance(self.network_allow, Unset):
            network_allow = self.network_allow

        resources: dict[str, Any] | Unset = UNSET
        if not isinstance(self.resources, Unset):
            resources = self.resources.to_dict()

        tools_allow: list[str] | Unset = UNSET
        if not isinstance(self.tools_allow, Unset):
            tools_allow = self.tools_allow

        tools_deny: list[str] | Unset = UNSET
        if not isinstance(self.tools_deny, Unset):
            tools_deny = self.tools_deny

        tool_prefix = self.tool_prefix

        timeout_seconds = self.timeout_seconds

        agents: list[str] | Unset = UNSET
        if not isinstance(self.agents, Unset):
            agents = self.agents

        enabled = self.enabled

        forward: list[str] | Unset = UNSET
        if not isinstance(self.forward, Unset):
            forward = []
            for forward_item_data in self.forward:
                forward_item = forward_item_data.value
                forward.append(forward_item)

        created_at: str | Unset = UNSET
        if not isinstance(self.created_at, Unset):
            created_at = self.created_at.isoformat()

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "transport": transport,
                "source": source,
                "name": name,
                "scope": scope,
                "approved": approved,
                "auth_state": auth_state,
            }
        )
        if url is not UNSET:
            field_dict["url"] = url
        if headers is not UNSET:
            field_dict["headers"] = headers
        if auth is not UNSET:
            field_dict["auth"] = auth
        if command is not UNSET:
            field_dict["command"] = command
        if image is not UNSET:
            field_dict["image"] = image
        if env is not UNSET:
            field_dict["env"] = env
        if secrets is not UNSET:
            field_dict["secrets"] = secrets
        if network_allow is not UNSET:
            field_dict["network_allow"] = network_allow
        if resources is not UNSET:
            field_dict["resources"] = resources
        if tools_allow is not UNSET:
            field_dict["tools_allow"] = tools_allow
        if tools_deny is not UNSET:
            field_dict["tools_deny"] = tools_deny
        if tool_prefix is not UNSET:
            field_dict["tool_prefix"] = tool_prefix
        if timeout_seconds is not UNSET:
            field_dict["timeout_seconds"] = timeout_seconds
        if agents is not UNSET:
            field_dict["agents"] = agents
        if enabled is not UNSET:
            field_dict["enabled"] = enabled
        if forward is not UNSET:
            field_dict["forward"] = forward
        if created_at is not UNSET:
            field_dict["created_at"] = created_at

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.mcp_auth import McpAuth  # noqa: PLC0415
        from ..models.mcp_server_spec_env import McpServerSpecEnv  # noqa: PLC0415
        from ..models.mcp_server_spec_headers import McpServerSpecHeaders  # noqa: PLC0415
        from ..models.mcp_server_spec_secrets import McpServerSpecSecrets  # noqa: PLC0415
        from ..models.resources import Resources  # noqa: PLC0415

        d = dict(src_dict)
        transport = McpTransport(d.pop("transport"))

        source = McpServerSource(d.pop("source"))

        name = d.pop("name")

        scope = d.pop("scope")

        approved = d.pop("approved")

        auth_state = McpServerAuthState(d.pop("auth_state"))

        url = d.pop("url", UNSET)

        _headers = d.pop("headers", UNSET)
        headers: McpServerSpecHeaders | Unset
        if isinstance(_headers, Unset):
            headers = UNSET
        else:
            headers = McpServerSpecHeaders.from_dict(_headers)

        _auth = d.pop("auth", UNSET)
        auth: McpAuth | Unset
        if isinstance(_auth, Unset):
            auth = UNSET
        else:
            auth = McpAuth.from_dict(_auth)

        command = cast(list[str], d.pop("command", UNSET))

        image = d.pop("image", UNSET)

        _env = d.pop("env", UNSET)
        env: McpServerSpecEnv | Unset
        if isinstance(_env, Unset):
            env = UNSET
        else:
            env = McpServerSpecEnv.from_dict(_env)

        _secrets = d.pop("secrets", UNSET)
        secrets: McpServerSpecSecrets | Unset
        if isinstance(_secrets, Unset):
            secrets = UNSET
        else:
            secrets = McpServerSpecSecrets.from_dict(_secrets)

        network_allow = cast(list[str], d.pop("network_allow", UNSET))

        _resources = d.pop("resources", UNSET)
        resources: Resources | Unset
        if isinstance(_resources, Unset):
            resources = UNSET
        else:
            resources = Resources.from_dict(_resources)

        tools_allow = cast(list[str], d.pop("tools_allow", UNSET))

        tools_deny = cast(list[str], d.pop("tools_deny", UNSET))

        tool_prefix = d.pop("tool_prefix", UNSET)

        timeout_seconds = d.pop("timeout_seconds", UNSET)

        agents = cast(list[str], d.pop("agents", UNSET))

        enabled = d.pop("enabled", UNSET)

        _forward = d.pop("forward", UNSET)
        forward: list[McpForward] | Unset = UNSET
        if _forward is not UNSET:
            forward = []
            for forward_item_data in _forward:
                forward_item = McpForward(forward_item_data)

                forward.append(forward_item)

        _created_at = d.pop("created_at", UNSET)
        created_at: datetime.datetime | Unset
        if isinstance(_created_at, Unset):
            created_at = UNSET
        else:
            created_at = datetime.datetime.fromisoformat(_created_at)

        mcp_server = cls(
            transport=transport,
            source=source,
            name=name,
            scope=scope,
            approved=approved,
            auth_state=auth_state,
            url=url,
            headers=headers,
            auth=auth,
            command=command,
            image=image,
            env=env,
            secrets=secrets,
            network_allow=network_allow,
            resources=resources,
            tools_allow=tools_allow,
            tools_deny=tools_deny,
            tool_prefix=tool_prefix,
            timeout_seconds=timeout_seconds,
            agents=agents,
            enabled=enabled,
            forward=forward,
            created_at=created_at,
        )

        mcp_server.additional_properties = d
        return mcp_server

    @property
    def additional_keys(self) -> list[str]:
        return list(self.additional_properties.keys())

    def __getitem__(self, key: str) -> Any:
        return self.additional_properties[key]

    def __setitem__(self, key: str, value: Any) -> None:
        self.additional_properties[key] = value

    def __delitem__(self, key: str) -> None:
        del self.additional_properties[key]

    def __contains__(self, key: str) -> bool:
        return key in self.additional_properties
