from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.log_level import LogLevel
from ..models.preset import Preset
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.approval_settings import ApprovalSettings
    from ..models.backend_info import BackendInfo
    from ..models.client_access import ClientAccess
    from ..models.mirror_info import MirrorInfo
    from ..models.network_log_info import NetworkLogInfo
    from ..models.notification_info import NotificationInfo
    from ..models.ssh_agent_info import SSHAgentInfo
    from ..models.system_info_paths import SystemInfoPaths
    from ..models.system_mcp_info import SystemMcpInfo
    from ..models.system_org_policy_info import SystemOrgPolicyInfo


T = TypeVar("T", bound="SystemInfo")


@_attrs_define
class SystemInfo:
    """
    Attributes:
        version (str):
        os (str):
        arch (str):
        backends (list[BackendInfo]):
        default_backend (str):
        paths (SystemInfoPaths):
        preset (Preset):
        approvals (ApprovalSettings):
        secret_store (str):
        sandboxes_total (int):
        sandboxes_running (int):
        commit (str | Unset):
        pid (int | Unset):
        uid (int | Unset):
        ssh_agent (SSHAgentInfo | Unset): The SSH agent of the host that the daemon forwards to sandboxes.
        mirror (MirrorInfo | Unset): The pull-through registry mirror of the daemon.
        network_log (NetworkLogInfo | Unset): The state of the network log. Its file is `paths.audit_log`.
        user_sid (str | Unset): The security identifier (SID) of the daemon user. Set only on Windows, where `uid` is
            not set.
        api_address (str | Unset): The address of the API: `unix:///path/to/sandpitd.sock`, or `npipe:////./pipe/NAME`
            on Windows.
        daemon_id (str | Unset): A random ID of this daemon. It does not change when the daemon restarts.
        client (ClientAccess | Unset): How the client of this request is connected, and its scope.
        kit_capabilities (list[str] | Unset): The capability types of kits that this daemon supports, for example
            `network-policy@2`.
        kit_spec_version (str | Unset): The version of the Kit Specification that the daemon uses, for example
            `3.0.0-m.14`.
        mcp (SystemMcpInfo | Unset):
        org_policy (SystemOrgPolicyInfo | Unset):
        notifications (NotificationInfo | Unset): How the daemon shows the notifications about the agents.
        log_level (LogLevel | Unset):
        settings_error (str | Unset): The error in the settings file. The daemon then uses the settings
            from before the error. Not set when the file is good.
        settings_restart_keys (list[str] | Unset): The settings with a new value that applies only after a restart of
            the daemon.
        features (list[str] | Unset): The names of the functions that a client can look for before it
            uses them. A daemon that does not have a function leaves its
            name out, and an old daemon does not send the field.
            `official-templates`: the daemon makes the official agent
            templates. `agent-versions`: the daemon has the operations
            `listAgents` and `updateAgent`. `base-templates`: the daemon
            knows the short names `slim`, `docker` and `full` of the base
            templates.
            `agent-run`: `createExec` has `agent_args`, `resume`, `prompt`
            and `headless`, and a create and a start have `start_agent`.
            `sensitive-folders`: a create and an update have
            `allow_sensitive_folders`.
            `agent-config`: a create has `agent_config`.
            `update-labels`: an update has `labels` and `remove_labels`.
            `base-image`: a create has `base_image`.
            `personal`: a create has `personal`.
            `package-caches`: a create has `caches` and `cache_scope`.
    """

    version: str
    os: str
    arch: str
    backends: list[BackendInfo]
    default_backend: str
    paths: SystemInfoPaths
    preset: Preset
    approvals: ApprovalSettings
    secret_store: str
    sandboxes_total: int
    sandboxes_running: int
    commit: str | Unset = UNSET
    pid: int | Unset = UNSET
    uid: int | Unset = UNSET
    ssh_agent: SSHAgentInfo | Unset = UNSET
    mirror: MirrorInfo | Unset = UNSET
    network_log: NetworkLogInfo | Unset = UNSET
    user_sid: str | Unset = UNSET
    api_address: str | Unset = UNSET
    daemon_id: str | Unset = UNSET
    client: ClientAccess | Unset = UNSET
    kit_capabilities: list[str] | Unset = UNSET
    kit_spec_version: str | Unset = UNSET
    mcp: SystemMcpInfo | Unset = UNSET
    org_policy: SystemOrgPolicyInfo | Unset = UNSET
    notifications: NotificationInfo | Unset = UNSET
    log_level: LogLevel | Unset = UNSET
    settings_error: str | Unset = UNSET
    settings_restart_keys: list[str] | Unset = UNSET
    features: list[str] | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        version = self.version

        os = self.os

        arch = self.arch

        backends = []
        for backends_item_data in self.backends:
            backends_item = backends_item_data.to_dict()
            backends.append(backends_item)

        default_backend = self.default_backend

        paths = self.paths.to_dict()

        preset = self.preset.value

        approvals = self.approvals.to_dict()

        secret_store = self.secret_store

        sandboxes_total = self.sandboxes_total

        sandboxes_running = self.sandboxes_running

        commit = self.commit

        pid = self.pid

        uid = self.uid

        ssh_agent: dict[str, Any] | Unset = UNSET
        if not isinstance(self.ssh_agent, Unset):
            ssh_agent = self.ssh_agent.to_dict()

        mirror: dict[str, Any] | Unset = UNSET
        if not isinstance(self.mirror, Unset):
            mirror = self.mirror.to_dict()

        network_log: dict[str, Any] | Unset = UNSET
        if not isinstance(self.network_log, Unset):
            network_log = self.network_log.to_dict()

        user_sid = self.user_sid

        api_address = self.api_address

        daemon_id = self.daemon_id

        client: dict[str, Any] | Unset = UNSET
        if not isinstance(self.client, Unset):
            client = self.client.to_dict()

        kit_capabilities: list[str] | Unset = UNSET
        if not isinstance(self.kit_capabilities, Unset):
            kit_capabilities = self.kit_capabilities

        kit_spec_version = self.kit_spec_version

        mcp: dict[str, Any] | Unset = UNSET
        if not isinstance(self.mcp, Unset):
            mcp = self.mcp.to_dict()

        org_policy: dict[str, Any] | Unset = UNSET
        if not isinstance(self.org_policy, Unset):
            org_policy = self.org_policy.to_dict()

        notifications: dict[str, Any] | Unset = UNSET
        if not isinstance(self.notifications, Unset):
            notifications = self.notifications.to_dict()

        log_level: str | Unset = UNSET
        if not isinstance(self.log_level, Unset):
            log_level = self.log_level.value

        settings_error = self.settings_error

        settings_restart_keys: list[str] | Unset = UNSET
        if not isinstance(self.settings_restart_keys, Unset):
            settings_restart_keys = self.settings_restart_keys

        features: list[str] | Unset = UNSET
        if not isinstance(self.features, Unset):
            features = self.features

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "version": version,
                "os": os,
                "arch": arch,
                "backends": backends,
                "default_backend": default_backend,
                "paths": paths,
                "preset": preset,
                "approvals": approvals,
                "secret_store": secret_store,
                "sandboxes_total": sandboxes_total,
                "sandboxes_running": sandboxes_running,
            }
        )
        if commit is not UNSET:
            field_dict["commit"] = commit
        if pid is not UNSET:
            field_dict["pid"] = pid
        if uid is not UNSET:
            field_dict["uid"] = uid
        if ssh_agent is not UNSET:
            field_dict["ssh_agent"] = ssh_agent
        if mirror is not UNSET:
            field_dict["mirror"] = mirror
        if network_log is not UNSET:
            field_dict["network_log"] = network_log
        if user_sid is not UNSET:
            field_dict["user_sid"] = user_sid
        if api_address is not UNSET:
            field_dict["api_address"] = api_address
        if daemon_id is not UNSET:
            field_dict["daemon_id"] = daemon_id
        if client is not UNSET:
            field_dict["client"] = client
        if kit_capabilities is not UNSET:
            field_dict["kit_capabilities"] = kit_capabilities
        if kit_spec_version is not UNSET:
            field_dict["kit_spec_version"] = kit_spec_version
        if mcp is not UNSET:
            field_dict["mcp"] = mcp
        if org_policy is not UNSET:
            field_dict["org_policy"] = org_policy
        if notifications is not UNSET:
            field_dict["notifications"] = notifications
        if log_level is not UNSET:
            field_dict["log_level"] = log_level
        if settings_error is not UNSET:
            field_dict["settings_error"] = settings_error
        if settings_restart_keys is not UNSET:
            field_dict["settings_restart_keys"] = settings_restart_keys
        if features is not UNSET:
            field_dict["features"] = features

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.approval_settings import ApprovalSettings  # noqa: PLC0415
        from ..models.backend_info import BackendInfo  # noqa: PLC0415
        from ..models.client_access import ClientAccess  # noqa: PLC0415
        from ..models.mirror_info import MirrorInfo  # noqa: PLC0415
        from ..models.network_log_info import NetworkLogInfo  # noqa: PLC0415
        from ..models.notification_info import NotificationInfo  # noqa: PLC0415
        from ..models.ssh_agent_info import SSHAgentInfo  # noqa: PLC0415
        from ..models.system_info_paths import SystemInfoPaths  # noqa: PLC0415
        from ..models.system_mcp_info import SystemMcpInfo  # noqa: PLC0415
        from ..models.system_org_policy_info import SystemOrgPolicyInfo  # noqa: PLC0415

        d = dict(src_dict)
        version = d.pop("version")

        os = d.pop("os")

        arch = d.pop("arch")

        backends = []
        _backends = d.pop("backends")
        for backends_item_data in _backends:
            backends_item = BackendInfo.from_dict(backends_item_data)

            backends.append(backends_item)

        default_backend = d.pop("default_backend")

        paths = SystemInfoPaths.from_dict(d.pop("paths"))

        preset = Preset(d.pop("preset"))

        approvals = ApprovalSettings.from_dict(d.pop("approvals"))

        secret_store = d.pop("secret_store")

        sandboxes_total = d.pop("sandboxes_total")

        sandboxes_running = d.pop("sandboxes_running")

        commit = d.pop("commit", UNSET)

        pid = d.pop("pid", UNSET)

        uid = d.pop("uid", UNSET)

        _ssh_agent = d.pop("ssh_agent", UNSET)
        ssh_agent: SSHAgentInfo | Unset
        if isinstance(_ssh_agent, Unset):
            ssh_agent = UNSET
        else:
            ssh_agent = SSHAgentInfo.from_dict(_ssh_agent)

        _mirror = d.pop("mirror", UNSET)
        mirror: MirrorInfo | Unset
        if isinstance(_mirror, Unset):
            mirror = UNSET
        else:
            mirror = MirrorInfo.from_dict(_mirror)

        _network_log = d.pop("network_log", UNSET)
        network_log: NetworkLogInfo | Unset
        if isinstance(_network_log, Unset):
            network_log = UNSET
        else:
            network_log = NetworkLogInfo.from_dict(_network_log)

        user_sid = d.pop("user_sid", UNSET)

        api_address = d.pop("api_address", UNSET)

        daemon_id = d.pop("daemon_id", UNSET)

        _client = d.pop("client", UNSET)
        client: ClientAccess | Unset
        if isinstance(_client, Unset):
            client = UNSET
        else:
            client = ClientAccess.from_dict(_client)

        kit_capabilities = cast(list[str], d.pop("kit_capabilities", UNSET))

        kit_spec_version = d.pop("kit_spec_version", UNSET)

        _mcp = d.pop("mcp", UNSET)
        mcp: SystemMcpInfo | Unset
        if isinstance(_mcp, Unset):
            mcp = UNSET
        else:
            mcp = SystemMcpInfo.from_dict(_mcp)

        _org_policy = d.pop("org_policy", UNSET)
        org_policy: SystemOrgPolicyInfo | Unset
        if isinstance(_org_policy, Unset):
            org_policy = UNSET
        else:
            org_policy = SystemOrgPolicyInfo.from_dict(_org_policy)

        _notifications = d.pop("notifications", UNSET)
        notifications: NotificationInfo | Unset
        if isinstance(_notifications, Unset):
            notifications = UNSET
        else:
            notifications = NotificationInfo.from_dict(_notifications)

        _log_level = d.pop("log_level", UNSET)
        log_level: LogLevel | Unset
        if isinstance(_log_level, Unset):
            log_level = UNSET
        else:
            log_level = LogLevel(_log_level)

        settings_error = d.pop("settings_error", UNSET)

        settings_restart_keys = cast(list[str], d.pop("settings_restart_keys", UNSET))

        features = cast(list[str], d.pop("features", UNSET))

        system_info = cls(
            version=version,
            os=os,
            arch=arch,
            backends=backends,
            default_backend=default_backend,
            paths=paths,
            preset=preset,
            approvals=approvals,
            secret_store=secret_store,
            sandboxes_total=sandboxes_total,
            sandboxes_running=sandboxes_running,
            commit=commit,
            pid=pid,
            uid=uid,
            ssh_agent=ssh_agent,
            mirror=mirror,
            network_log=network_log,
            user_sid=user_sid,
            api_address=api_address,
            daemon_id=daemon_id,
            client=client,
            kit_capabilities=kit_capabilities,
            kit_spec_version=kit_spec_version,
            mcp=mcp,
            org_policy=org_policy,
            notifications=notifications,
            log_level=log_level,
            settings_error=settings_error,
            settings_restart_keys=settings_restart_keys,
            features=features,
        )

        system_info.additional_properties = d
        return system_info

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
