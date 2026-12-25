from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.restart_policy import RestartPolicy
from ..models.workspace_mode import WorkspaceMode
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.bundle_sandbox_env import BundleSandboxEnv
    from ..models.bundle_sandbox_labels import BundleSandboxLabels
    from ..models.display_size import DisplaySize
    from ..models.mount import Mount
    from ..models.port import Port
    from ..models.resources import Resources
    from ..models.ssh_agent_config import SSHAgentConfig
    from ..models.template_ref import TemplateRef


T = TypeVar("T", bound="BundleSandbox")


@_attrs_define
class BundleSandbox:
    """The settings of the sandbox in a move bundle.

    Attributes:
        name (str):
        agent (str):
        mode (WorkspaceMode): `direct`, `mountless`, `clone` and `review` are available.

            In `review` mode, the host workspace is the read-only lower layer of
            an overlay, and the writes of the sandbox go to an upper layer on the
            sandbox disk. The host gets the changes only when you apply them.
            `GET /v1/sandboxes/{id}/diff` shows the changes, and
            `POST /v1/sandboxes/{id}/apply` copies the accepted changes to the
            host. Extra mounts must be read-only.

            In `clone` mode, the workspace must be the top folder of a Git
            repository. The guest gets the workspace read-only at
            `/run/sandbox/source`, and the sandbox makes a private clone on its
            disk at the first start. The host repository gets the remote
            `sandpit-<name>`, so that you can fetch the work of the sandbox.

            A create in `clone` mode fails with `invalid_argument` when the
            workspace is not the top folder of a Git repository, or when the
            request has `shadows` or `worktree`. It fails with `conflict` when the
            host repository has a remote `sandpit-<name>` with a URL other than
            `sandpit::<name>`. When you remove the sandbox, the daemon also
            removes the remote. If the daemon cannot remove the remote, the remove
            does not fail.
        template (TemplateRef):
        resources (Resources):
        created_at (datetime.datetime):
        workspace (str | Unset): The workspace on the source host.
        mounts (list[Mount] | Unset):
        shadows (list[str] | Unset):
        shadow_files (list[str] | Unset): The items of `shadows` that are files. The others are folders.
        workdir (str | Unset):
        labels (BundleSandboxLabels | Unset):
        env (BundleSandboxEnv | Unset):
        agent_args (list[str] | Unset):
        ssh_agent (SSHAgentConfig | Unset): SSH agent forwarding for a sandbox. The settings are fixed when the
            sandbox is created. The guest gets `SSH_AUTH_SOCK`, and sees only the
            keys in `keys`. The private keys stay in the agent of the host.
        ports (list[Port] | Unset):
        display (DisplaySize | Unset): The screen size of a virtual display, from 640x480 to 3840x2160.
        shadow_dirs (list[str] | Unset): The guest paths of the shadow folders and files on the disk image, by their
            number. Not set means the order of `shadows`.
        restart_policy (RestartPolicy | Unset): What the daemon does when it starts and the sandbox does not run, for
            example after a restart of the computer. `no`: the sandbox stays
            stopped. `unless-stopped`: the daemon starts the sandbox when it ran
            before and nobody stopped it.
        idle_timeout_seconds (int | Unset):
    """

    name: str
    agent: str
    mode: WorkspaceMode
    template: TemplateRef
    resources: Resources
    created_at: datetime.datetime
    workspace: str | Unset = UNSET
    mounts: list[Mount] | Unset = UNSET
    shadows: list[str] | Unset = UNSET
    shadow_files: list[str] | Unset = UNSET
    workdir: str | Unset = UNSET
    labels: BundleSandboxLabels | Unset = UNSET
    env: BundleSandboxEnv | Unset = UNSET
    agent_args: list[str] | Unset = UNSET
    ssh_agent: SSHAgentConfig | Unset = UNSET
    ports: list[Port] | Unset = UNSET
    display: DisplaySize | Unset = UNSET
    shadow_dirs: list[str] | Unset = UNSET
    restart_policy: RestartPolicy | Unset = UNSET
    idle_timeout_seconds: int | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        name = self.name

        agent = self.agent

        mode = self.mode.value

        template = self.template.to_dict()

        resources = self.resources.to_dict()

        created_at = self.created_at.isoformat()

        workspace = self.workspace

        mounts: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.mounts, Unset):
            mounts = []
            for mounts_item_data in self.mounts:
                mounts_item = mounts_item_data.to_dict()
                mounts.append(mounts_item)

        shadows: list[str] | Unset = UNSET
        if not isinstance(self.shadows, Unset):
            shadows = self.shadows

        shadow_files: list[str] | Unset = UNSET
        if not isinstance(self.shadow_files, Unset):
            shadow_files = self.shadow_files

        workdir = self.workdir

        labels: dict[str, Any] | Unset = UNSET
        if not isinstance(self.labels, Unset):
            labels = self.labels.to_dict()

        env: dict[str, Any] | Unset = UNSET
        if not isinstance(self.env, Unset):
            env = self.env.to_dict()

        agent_args: list[str] | Unset = UNSET
        if not isinstance(self.agent_args, Unset):
            agent_args = self.agent_args

        ssh_agent: dict[str, Any] | Unset = UNSET
        if not isinstance(self.ssh_agent, Unset):
            ssh_agent = self.ssh_agent.to_dict()

        ports: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.ports, Unset):
            ports = []
            for ports_item_data in self.ports:
                ports_item = ports_item_data.to_dict()
                ports.append(ports_item)

        display: dict[str, Any] | Unset = UNSET
        if not isinstance(self.display, Unset):
            display = self.display.to_dict()

        shadow_dirs: list[str] | Unset = UNSET
        if not isinstance(self.shadow_dirs, Unset):
            shadow_dirs = self.shadow_dirs

        restart_policy: str | Unset = UNSET
        if not isinstance(self.restart_policy, Unset):
            restart_policy = self.restart_policy.value

        idle_timeout_seconds = self.idle_timeout_seconds

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "name": name,
                "agent": agent,
                "mode": mode,
                "template": template,
                "resources": resources,
                "created_at": created_at,
            }
        )
        if workspace is not UNSET:
            field_dict["workspace"] = workspace
        if mounts is not UNSET:
            field_dict["mounts"] = mounts
        if shadows is not UNSET:
            field_dict["shadows"] = shadows
        if shadow_files is not UNSET:
            field_dict["shadow_files"] = shadow_files
        if workdir is not UNSET:
            field_dict["workdir"] = workdir
        if labels is not UNSET:
            field_dict["labels"] = labels
        if env is not UNSET:
            field_dict["env"] = env
        if agent_args is not UNSET:
            field_dict["agent_args"] = agent_args
        if ssh_agent is not UNSET:
            field_dict["ssh_agent"] = ssh_agent
        if ports is not UNSET:
            field_dict["ports"] = ports
        if display is not UNSET:
            field_dict["display"] = display
        if shadow_dirs is not UNSET:
            field_dict["shadow_dirs"] = shadow_dirs
        if restart_policy is not UNSET:
            field_dict["restart_policy"] = restart_policy
        if idle_timeout_seconds is not UNSET:
            field_dict["idle_timeout_seconds"] = idle_timeout_seconds

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.bundle_sandbox_env import BundleSandboxEnv  # noqa: PLC0415
        from ..models.bundle_sandbox_labels import BundleSandboxLabels  # noqa: PLC0415
        from ..models.display_size import DisplaySize  # noqa: PLC0415
        from ..models.mount import Mount  # noqa: PLC0415
        from ..models.port import Port  # noqa: PLC0415
        from ..models.resources import Resources  # noqa: PLC0415
        from ..models.ssh_agent_config import SSHAgentConfig  # noqa: PLC0415
        from ..models.template_ref import TemplateRef  # noqa: PLC0415

        d = dict(src_dict)
        name = d.pop("name")

        agent = d.pop("agent")

        mode = WorkspaceMode(d.pop("mode"))

        template = TemplateRef.from_dict(d.pop("template"))

        resources = Resources.from_dict(d.pop("resources"))

        created_at = datetime.datetime.fromisoformat(d.pop("created_at"))

        workspace = d.pop("workspace", UNSET)

        _mounts = d.pop("mounts", UNSET)
        mounts: list[Mount] | Unset = UNSET
        if _mounts is not UNSET:
            mounts = []
            for mounts_item_data in _mounts:
                mounts_item = Mount.from_dict(mounts_item_data)

                mounts.append(mounts_item)

        shadows = cast(list[str], d.pop("shadows", UNSET))

        shadow_files = cast(list[str], d.pop("shadow_files", UNSET))

        workdir = d.pop("workdir", UNSET)

        _labels = d.pop("labels", UNSET)
        labels: BundleSandboxLabels | Unset
        if isinstance(_labels, Unset):
            labels = UNSET
        else:
            labels = BundleSandboxLabels.from_dict(_labels)

        _env = d.pop("env", UNSET)
        env: BundleSandboxEnv | Unset
        if isinstance(_env, Unset):
            env = UNSET
        else:
            env = BundleSandboxEnv.from_dict(_env)

        agent_args = cast(list[str], d.pop("agent_args", UNSET))

        _ssh_agent = d.pop("ssh_agent", UNSET)
        ssh_agent: SSHAgentConfig | Unset
        if isinstance(_ssh_agent, Unset):
            ssh_agent = UNSET
        else:
            ssh_agent = SSHAgentConfig.from_dict(_ssh_agent)

        _ports = d.pop("ports", UNSET)
        ports: list[Port] | Unset = UNSET
        if _ports is not UNSET:
            ports = []
            for ports_item_data in _ports:
                ports_item = Port.from_dict(ports_item_data)

                ports.append(ports_item)

        _display = d.pop("display", UNSET)
        display: DisplaySize | Unset
        if isinstance(_display, Unset):
            display = UNSET
        else:
            display = DisplaySize.from_dict(_display)

        shadow_dirs = cast(list[str], d.pop("shadow_dirs", UNSET))

        _restart_policy = d.pop("restart_policy", UNSET)
        restart_policy: RestartPolicy | Unset
        if isinstance(_restart_policy, Unset):
            restart_policy = UNSET
        else:
            restart_policy = RestartPolicy(_restart_policy)

        idle_timeout_seconds = d.pop("idle_timeout_seconds", UNSET)

        bundle_sandbox = cls(
            name=name,
            agent=agent,
            mode=mode,
            template=template,
            resources=resources,
            created_at=created_at,
            workspace=workspace,
            mounts=mounts,
            shadows=shadows,
            shadow_files=shadow_files,
            workdir=workdir,
            labels=labels,
            env=env,
            agent_args=agent_args,
            ssh_agent=ssh_agent,
            ports=ports,
            display=display,
            shadow_dirs=shadow_dirs,
            restart_policy=restart_policy,
            idle_timeout_seconds=idle_timeout_seconds,
        )

        bundle_sandbox.additional_properties = d
        return bundle_sandbox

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
