from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.sandbox_state import SandboxState
from ..models.workspace_mode import WorkspaceMode
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.agent_session import AgentSession
    from ..models.clone_info import CloneInfo
    from ..models.copied_files import CopiedFiles
    from ..models.display_size import DisplaySize
    from ..models.guard_info import GuardInfo
    from ..models.mount import Mount
    from ..models.port import Port
    from ..models.resources import Resources
    from ..models.review_info import ReviewInfo
    from ..models.sandbox_helper import SandboxHelper
    from ..models.sandbox_kit_summary import SandboxKitSummary
    from ..models.sandbox_labels import SandboxLabels
    from ..models.ssh_agent_config import SSHAgentConfig
    from ..models.template_ref import TemplateRef
    from ..models.worktree_info import WorktreeInfo


T = TypeVar("T", bound="Sandbox")


@_attrs_define
class Sandbox:
    """
    Attributes:
        id (str):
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
        backend (str):
        template (TemplateRef):
        state (SandboxState):
        resources (Resources):
        mounts (list[Mount]): The host folders in the sandbox. Each source is a real path, with no symbolic links. When
            the sandbox has a workspace, the first mount is the workspace.
        created_at (datetime.datetime):
        workspace (str | Unset): Empty for a mountless sandbox.
        error (str | Unset):
        shadows (list[str] | Unset): The paths in the sandbox that have a sandbox-local folder or file.
        shadow_files (list[str] | Unset): The items of `shadows` that are files. The others are folders.
        workdir (str | Unset): The folder where the agent starts.
        started_at (datetime.datetime | None | Unset):
        limited (list[str] | Unset): Features that work only partly in this sandbox:

            - `docker`: the Docker Engine runs with extra settings of the
              gVisor backend.
            - `docker-network`: containers on a Docker bridge network have no
              network access. Containers with `--network=host` work.
            - `file-events`: the sandbox has more folders than the watch
              limit, so some changes on the host do not cause file events in
              the guest.
        warnings (list[str] | Unset):
        disk_usage_bytes (int | Unset):
        memory_usage_bytes (int | Unset): The memory that the sandbox uses on the host while it runs. Not set when the
            daemon cannot measure it.
        agent_session (AgentSession | Unset):
        services (list[str] | Unset): Credential services with a placeholder in this sandbox.
        ports (list[Port] | Unset): The published ports of the sandbox, with their live state.
        clone (CloneInfo | Unset): The clone of a sandbox in `clone` mode. Set only in `clone` mode.
        worktree (WorktreeInfo | Unset): The Git worktree of a sandbox. Set only when `SandboxCreate.worktree` gave the
            workspace.
        copied_files (CopiedFiles | Unset): The files that Git does not have, or that were not committed, and that the
            daemon copied from the workspace into the new clone or worktree. Set only when there is one.
        shared_with (list[str] | Unset): The names of the other running sandboxes that can write files in
            the workspace of this sandbox. Not set when there is none. For
            parallel agents, use the mode `clone` or `worktree`.
        guard (GuardInfo | Unset): The open alerts of the workspace guards for this sandbox. Not set when there is none.
        ssh_agent (SSHAgentConfig | Unset): SSH agent forwarding for a sandbox. The settings are fixed when the
            sandbox is created. The guest gets `SSH_AUTH_SOCK`, and sees only the
            keys in `keys`. The private keys stay in the agent of the host.
        display (DisplaySize | Unset): The screen size of a virtual display, from 640x480 to 3840x2160.
        labels (SandboxLabels | Unset): Labels of the sandbox, for tools such as `sandpit env up`. A
            sandbox has at most 32 labels. A key has 1 to 128 characters:
            lower-case letters, digits, `.`, `_`, `/` and `-`, and it starts
            and ends with a letter or a digit. A value has at most 512 bytes
            of printable text.
        cpu_usage_ns (int | Unset): The CPU time that the sandbox used on the host since it started,
            in nanoseconds. Not set when the daemon cannot measure it.
        review (ReviewInfo | Unset): The state of a sandbox in review mode. Set only in `review` mode.
        kit (SandboxKitSummary | Unset): The kits of a sandbox. Set only for a sandbox with kits.
        helper (SandboxHelper | Unset): Set only for a helper sandbox that the daemon made to run a local MCP server.
    """

    id: str
    name: str
    agent: str
    mode: WorkspaceMode
    backend: str
    template: TemplateRef
    state: SandboxState
    resources: Resources
    mounts: list[Mount]
    created_at: datetime.datetime
    workspace: str | Unset = UNSET
    error: str | Unset = UNSET
    shadows: list[str] | Unset = UNSET
    shadow_files: list[str] | Unset = UNSET
    workdir: str | Unset = UNSET
    started_at: datetime.datetime | None | Unset = UNSET
    limited: list[str] | Unset = UNSET
    warnings: list[str] | Unset = UNSET
    disk_usage_bytes: int | Unset = UNSET
    memory_usage_bytes: int | Unset = UNSET
    agent_session: AgentSession | Unset = UNSET
    services: list[str] | Unset = UNSET
    ports: list[Port] | Unset = UNSET
    clone: CloneInfo | Unset = UNSET
    worktree: WorktreeInfo | Unset = UNSET
    copied_files: CopiedFiles | Unset = UNSET
    shared_with: list[str] | Unset = UNSET
    guard: GuardInfo | Unset = UNSET
    ssh_agent: SSHAgentConfig | Unset = UNSET
    display: DisplaySize | Unset = UNSET
    labels: SandboxLabels | Unset = UNSET
    cpu_usage_ns: int | Unset = UNSET
    review: ReviewInfo | Unset = UNSET
    kit: SandboxKitSummary | Unset = UNSET
    helper: SandboxHelper | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        id = self.id

        name = self.name

        agent = self.agent

        mode = self.mode.value

        backend = self.backend

        template = self.template.to_dict()

        state = self.state.value

        resources = self.resources.to_dict()

        mounts = []
        for mounts_item_data in self.mounts:
            mounts_item = mounts_item_data.to_dict()
            mounts.append(mounts_item)

        created_at = self.created_at.isoformat()

        workspace = self.workspace

        error = self.error

        shadows: list[str] | Unset = UNSET
        if not isinstance(self.shadows, Unset):
            shadows = self.shadows

        shadow_files: list[str] | Unset = UNSET
        if not isinstance(self.shadow_files, Unset):
            shadow_files = self.shadow_files

        workdir = self.workdir

        started_at: None | str | Unset
        if isinstance(self.started_at, Unset):
            started_at = UNSET
        elif isinstance(self.started_at, datetime.datetime):
            started_at = self.started_at.isoformat()
        else:
            started_at = self.started_at

        limited: list[str] | Unset = UNSET
        if not isinstance(self.limited, Unset):
            limited = self.limited

        warnings: list[str] | Unset = UNSET
        if not isinstance(self.warnings, Unset):
            warnings = self.warnings

        disk_usage_bytes = self.disk_usage_bytes

        memory_usage_bytes = self.memory_usage_bytes

        agent_session: dict[str, Any] | Unset = UNSET
        if not isinstance(self.agent_session, Unset):
            agent_session = self.agent_session.to_dict()

        services: list[str] | Unset = UNSET
        if not isinstance(self.services, Unset):
            services = self.services

        ports: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.ports, Unset):
            ports = []
            for ports_item_data in self.ports:
                ports_item = ports_item_data.to_dict()
                ports.append(ports_item)

        clone: dict[str, Any] | Unset = UNSET
        if not isinstance(self.clone, Unset):
            clone = self.clone.to_dict()

        worktree: dict[str, Any] | Unset = UNSET
        if not isinstance(self.worktree, Unset):
            worktree = self.worktree.to_dict()

        copied_files: dict[str, Any] | Unset = UNSET
        if not isinstance(self.copied_files, Unset):
            copied_files = self.copied_files.to_dict()

        shared_with: list[str] | Unset = UNSET
        if not isinstance(self.shared_with, Unset):
            shared_with = self.shared_with

        guard: dict[str, Any] | Unset = UNSET
        if not isinstance(self.guard, Unset):
            guard = self.guard.to_dict()

        ssh_agent: dict[str, Any] | Unset = UNSET
        if not isinstance(self.ssh_agent, Unset):
            ssh_agent = self.ssh_agent.to_dict()

        display: dict[str, Any] | Unset = UNSET
        if not isinstance(self.display, Unset):
            display = self.display.to_dict()

        labels: dict[str, Any] | Unset = UNSET
        if not isinstance(self.labels, Unset):
            labels = self.labels.to_dict()

        cpu_usage_ns = self.cpu_usage_ns

        review: dict[str, Any] | Unset = UNSET
        if not isinstance(self.review, Unset):
            review = self.review.to_dict()

        kit: dict[str, Any] | Unset = UNSET
        if not isinstance(self.kit, Unset):
            kit = self.kit.to_dict()

        helper: dict[str, Any] | Unset = UNSET
        if not isinstance(self.helper, Unset):
            helper = self.helper.to_dict()

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "id": id,
                "name": name,
                "agent": agent,
                "mode": mode,
                "backend": backend,
                "template": template,
                "state": state,
                "resources": resources,
                "mounts": mounts,
                "created_at": created_at,
            }
        )
        if workspace is not UNSET:
            field_dict["workspace"] = workspace
        if error is not UNSET:
            field_dict["error"] = error
        if shadows is not UNSET:
            field_dict["shadows"] = shadows
        if shadow_files is not UNSET:
            field_dict["shadow_files"] = shadow_files
        if workdir is not UNSET:
            field_dict["workdir"] = workdir
        if started_at is not UNSET:
            field_dict["started_at"] = started_at
        if limited is not UNSET:
            field_dict["limited"] = limited
        if warnings is not UNSET:
            field_dict["warnings"] = warnings
        if disk_usage_bytes is not UNSET:
            field_dict["disk_usage_bytes"] = disk_usage_bytes
        if memory_usage_bytes is not UNSET:
            field_dict["memory_usage_bytes"] = memory_usage_bytes
        if agent_session is not UNSET:
            field_dict["agent_session"] = agent_session
        if services is not UNSET:
            field_dict["services"] = services
        if ports is not UNSET:
            field_dict["ports"] = ports
        if clone is not UNSET:
            field_dict["clone"] = clone
        if worktree is not UNSET:
            field_dict["worktree"] = worktree
        if copied_files is not UNSET:
            field_dict["copied_files"] = copied_files
        if shared_with is not UNSET:
            field_dict["shared_with"] = shared_with
        if guard is not UNSET:
            field_dict["guard"] = guard
        if ssh_agent is not UNSET:
            field_dict["ssh_agent"] = ssh_agent
        if display is not UNSET:
            field_dict["display"] = display
        if labels is not UNSET:
            field_dict["labels"] = labels
        if cpu_usage_ns is not UNSET:
            field_dict["cpu_usage_ns"] = cpu_usage_ns
        if review is not UNSET:
            field_dict["review"] = review
        if kit is not UNSET:
            field_dict["kit"] = kit
        if helper is not UNSET:
            field_dict["helper"] = helper

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.agent_session import AgentSession  # noqa: PLC0415
        from ..models.clone_info import CloneInfo  # noqa: PLC0415
        from ..models.copied_files import CopiedFiles  # noqa: PLC0415
        from ..models.display_size import DisplaySize  # noqa: PLC0415
        from ..models.guard_info import GuardInfo  # noqa: PLC0415
        from ..models.mount import Mount  # noqa: PLC0415
        from ..models.port import Port  # noqa: PLC0415
        from ..models.resources import Resources  # noqa: PLC0415
        from ..models.review_info import ReviewInfo  # noqa: PLC0415
        from ..models.sandbox_helper import SandboxHelper  # noqa: PLC0415
        from ..models.sandbox_kit_summary import SandboxKitSummary  # noqa: PLC0415
        from ..models.sandbox_labels import SandboxLabels  # noqa: PLC0415
        from ..models.ssh_agent_config import SSHAgentConfig  # noqa: PLC0415
        from ..models.template_ref import TemplateRef  # noqa: PLC0415
        from ..models.worktree_info import WorktreeInfo  # noqa: PLC0415

        d = dict(src_dict)
        id = d.pop("id")

        name = d.pop("name")

        agent = d.pop("agent")

        mode = WorkspaceMode(d.pop("mode"))

        backend = d.pop("backend")

        template = TemplateRef.from_dict(d.pop("template"))

        state = SandboxState(d.pop("state"))

        resources = Resources.from_dict(d.pop("resources"))

        mounts = []
        _mounts = d.pop("mounts")
        for mounts_item_data in _mounts:
            mounts_item = Mount.from_dict(mounts_item_data)

            mounts.append(mounts_item)

        created_at = datetime.datetime.fromisoformat(d.pop("created_at"))

        workspace = d.pop("workspace", UNSET)

        error = d.pop("error", UNSET)

        shadows = cast(list[str], d.pop("shadows", UNSET))

        shadow_files = cast(list[str], d.pop("shadow_files", UNSET))

        workdir = d.pop("workdir", UNSET)

        def _parse_started_at(data: object) -> datetime.datetime | None | Unset:
            if data is None:
                return data
            if isinstance(data, Unset):
                return data
            try:
                if not isinstance(data, str):
                    raise TypeError()
                started_at_type_0 = datetime.datetime.fromisoformat(data)

                return started_at_type_0
            except (TypeError, ValueError, AttributeError, KeyError):
                pass
            return cast(datetime.datetime | None | Unset, data)

        started_at = _parse_started_at(d.pop("started_at", UNSET))

        limited = cast(list[str], d.pop("limited", UNSET))

        warnings = cast(list[str], d.pop("warnings", UNSET))

        disk_usage_bytes = d.pop("disk_usage_bytes", UNSET)

        memory_usage_bytes = d.pop("memory_usage_bytes", UNSET)

        _agent_session = d.pop("agent_session", UNSET)
        agent_session: AgentSession | Unset
        if isinstance(_agent_session, Unset):
            agent_session = UNSET
        else:
            agent_session = AgentSession.from_dict(_agent_session)

        services = cast(list[str], d.pop("services", UNSET))

        _ports = d.pop("ports", UNSET)
        ports: list[Port] | Unset = UNSET
        if _ports is not UNSET:
            ports = []
            for ports_item_data in _ports:
                ports_item = Port.from_dict(ports_item_data)

                ports.append(ports_item)

        _clone = d.pop("clone", UNSET)
        clone: CloneInfo | Unset
        if isinstance(_clone, Unset):
            clone = UNSET
        else:
            clone = CloneInfo.from_dict(_clone)

        _worktree = d.pop("worktree", UNSET)
        worktree: WorktreeInfo | Unset
        if isinstance(_worktree, Unset):
            worktree = UNSET
        else:
            worktree = WorktreeInfo.from_dict(_worktree)

        _copied_files = d.pop("copied_files", UNSET)
        copied_files: CopiedFiles | Unset
        if isinstance(_copied_files, Unset):
            copied_files = UNSET
        else:
            copied_files = CopiedFiles.from_dict(_copied_files)

        shared_with = cast(list[str], d.pop("shared_with", UNSET))

        _guard = d.pop("guard", UNSET)
        guard: GuardInfo | Unset
        if isinstance(_guard, Unset):
            guard = UNSET
        else:
            guard = GuardInfo.from_dict(_guard)

        _ssh_agent = d.pop("ssh_agent", UNSET)
        ssh_agent: SSHAgentConfig | Unset
        if isinstance(_ssh_agent, Unset):
            ssh_agent = UNSET
        else:
            ssh_agent = SSHAgentConfig.from_dict(_ssh_agent)

        _display = d.pop("display", UNSET)
        display: DisplaySize | Unset
        if isinstance(_display, Unset):
            display = UNSET
        else:
            display = DisplaySize.from_dict(_display)

        _labels = d.pop("labels", UNSET)
        labels: SandboxLabels | Unset
        if isinstance(_labels, Unset):
            labels = UNSET
        else:
            labels = SandboxLabels.from_dict(_labels)

        cpu_usage_ns = d.pop("cpu_usage_ns", UNSET)

        _review = d.pop("review", UNSET)
        review: ReviewInfo | Unset
        if isinstance(_review, Unset):
            review = UNSET
        else:
            review = ReviewInfo.from_dict(_review)

        _kit = d.pop("kit", UNSET)
        kit: SandboxKitSummary | Unset
        if isinstance(_kit, Unset):
            kit = UNSET
        else:
            kit = SandboxKitSummary.from_dict(_kit)

        _helper = d.pop("helper", UNSET)
        helper: SandboxHelper | Unset
        if isinstance(_helper, Unset):
            helper = UNSET
        else:
            helper = SandboxHelper.from_dict(_helper)

        sandbox = cls(
            id=id,
            name=name,
            agent=agent,
            mode=mode,
            backend=backend,
            template=template,
            state=state,
            resources=resources,
            mounts=mounts,
            created_at=created_at,
            workspace=workspace,
            error=error,
            shadows=shadows,
            shadow_files=shadow_files,
            workdir=workdir,
            started_at=started_at,
            limited=limited,
            warnings=warnings,
            disk_usage_bytes=disk_usage_bytes,
            memory_usage_bytes=memory_usage_bytes,
            agent_session=agent_session,
            services=services,
            ports=ports,
            clone=clone,
            worktree=worktree,
            copied_files=copied_files,
            shared_with=shared_with,
            guard=guard,
            ssh_agent=ssh_agent,
            display=display,
            labels=labels,
            cpu_usage_ns=cpu_usage_ns,
            review=review,
            kit=kit,
            helper=helper,
        )

        sandbox.additional_properties = d
        return sandbox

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
