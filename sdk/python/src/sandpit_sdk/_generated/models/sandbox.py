from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.restart_policy import RestartPolicy
from ..models.sandbox_repair import SandboxRepair
from ..models.sandbox_state import SandboxState
from ..models.workspace_mode import WorkspaceMode
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.agent_session import AgentSession
    from ..models.agent_status import AgentStatus
    from ..models.clone_info import CloneInfo
    from ..models.copied_files import CopiedFiles
    from ..models.display_size import DisplaySize
    from ..models.fork_source import ForkSource
    from ..models.guard_info import GuardInfo
    from ..models.listening_port import ListeningPort
    from ..models.memory_kill import MemoryKill
    from ..models.model_server import ModelServer
    from ..models.mount import Mount
    from ..models.port import Port
    from ..models.resources import Resources
    from ..models.review_info import ReviewInfo
    from ..models.sandbox_accounts import SandboxAccounts
    from ..models.sandbox_builder import SandboxBuilder
    from ..models.sandbox_caches import SandboxCaches
    from ..models.sandbox_helper import SandboxHelper
    from ..models.sandbox_kit_summary import SandboxKitSummary
    from ..models.sandbox_labels import SandboxLabels
    from ..models.sandbox_pending import SandboxPending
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
        state (SandboxState): A sandbox stays `starting` until the lifecycle commands of its kits
            and the clone of its workspace end. In the state `error`, `error` of
            the sandbox says why, and `repair` says what the sandbox needs. A
            start of a sandbox in this state with no `repair` tries again.
        resources (Resources):
        mounts (list[Mount]): The host folders in the sandbox. Each source is a real path, with no symbolic links. When
            the sandbox has a workspace, the first mount is the workspace.
        created_at (datetime.datetime):
        agent_changed (bool | Unset): True when the agent file of the agent changed after this sandbox
            was made. The sandbox keeps the earlier values. A new sandbox
            gets the new values. Set only in the answer of `getSandbox`.
        workspace (str | Unset): Empty for a mountless sandbox.
        operation (str | Unset): The ID of the operation that works on the sandbox now, for
            example the create of another client. Only `GET
            /v1/sandboxes/{id}` gives it, and only in the states `creating`,
            `starting`, `stopping` and `removing`.
        error (str | Unset):
        repair (SandboxRepair | Unset): What a sandbox needs before it can start again. A sandbox gets it
            when an operation on it fails half way, or when the daemon or the
            host stops during the operation.

            - `create`: the sandbox is not complete. Create it again with the
              same name, agent and workspace: the daemon then completes the
              sandbox and keeps its ID. Or remove it.
            - `recreate`: the disk of the sandbox is not complete. Recreate the
              sandbox, or remove it.
            - `remove`: a part of the data of the sandbox is gone. Remove the
              sandbox.
            - `state-file`: the daemon cannot read the state file of the
              sandbox, and `error` says why. The other fields of the sandbox can
              be empty. Correct the file and restart the daemon, or remove the
              sandbox with `force`.
        stop_reason (str | Unset): Why the sandbox stopped, when no user stopped it. It is also
            there while the daemon stops the sandbox. `error` has the text
            for the user. A later version can have more reasons.

            - `disk-limit`: the disk used more than its limit, and the
              daemon stopped the sandbox.
            - `memory-limit`: the sandbox needed more than its memory limit,
              and the kernel of the host stopped it.
            - `host-memory`: the host had no free memory, and its kernel
              stopped the sandbox.
            - `idle-timeout`: nobody used the sandbox for its idle timeout,
              and the daemon stopped it.
        shadows (list[str] | Unset): The paths in the sandbox that have a sandbox-local folder or file.
        shadow_files (list[str] | Unset): The items of `shadows` that are files. The others are folders.
        workdir (str | Unset): The folder where the agent starts.
        agent_args (list[str] | Unset): The arguments that the sandbox keeps for each start of the agent.
        agent_config (bool | Unset): True when the sandbox gets the configuration files of the user for the agent at its
            next start.
        personal (bool | Unset): False when the sandbox was made without the personal setup of the settings. Else the
            field is not there.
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
        disk_stop_bytes (int | Unset): Set only for a running sandbox that started above its disk limit.
            The daemon stops the sandbox when the disk uses more than this
            number of bytes. Delete files in the sandbox, or copy your work
            out of it.
        memory_usage_bytes (int | Unset): The memory that the sandbox uses while it runs, in bytes. On
            gVisor and libkrun, this is the memory on the host. On vz and
            openvmm, the guest reports the memory that its programs use, and
            the microVM can use more memory on the host. Not set when the
            daemon cannot measure it.
        memory_kill (MemoryKill | Unset): The processes in a running sandbox that the kernel of the host
            stopped because of the memory, since the sandbox started. The sandbox
            continues to run. Only the gVisor backend can tell it. Not set when
            there is no such process. When the kernel stops the sandbox itself,
            see `stop_reason`.
        agent_session (AgentSession | Unset):
        agent_status (AgentStatus | Unset): The state of the agent of a running sandbox. It comes from programs
            in the sandbox, so use it only as information for the user. It is
            not set when the sandbox does not run, before the agent starts, and
            when the sandbox started with an older version of Sandpit.
        services (list[str] | Unset): Credential services with a placeholder in this sandbox.
        ports (list[Port] | Unset): The published ports of the sandbox, with their live state.
        accounts (SandboxAccounts | Unset): The accounts of the sandbox: the name of the account of each
            credential service that does not use the global secret.
        listening_ports (list[ListeningPort] | Unset): The TCP ports that programs in the running sandbox listen on,
            sorted by port, also the ports that are not published. Not set
            when no program listens, and when the guest agent of the sandbox
            is too old to report them. The data comes from the guest: do not
            trust it.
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
        cpu_usage_ns (int | Unset): The CPU time that the sandbox used since it started, in
            nanoseconds. On vz and openvmm, the guest reports the time that
            its CPUs did work. Not set when the daemon cannot measure it.
        review (ReviewInfo | Unset): The state of a sandbox in review mode. Set only in `review` mode.
        history_gap (str | Unset): One sentence that tells why the history can miss conversations of
            the agent. A remove of the sandbox then loses them. To copy them,
            start the sandbox and stop it again. Only for a sandbox that does
            not run. Not set when the history has all conversations, and when
            Sandpit keeps no history for the sandbox.
        kit (SandboxKitSummary | Unset): The kits of a sandbox. Set only for a sandbox with kits.
        helper (SandboxHelper | Unset): Set only for a helper sandbox that the daemon made.
        builder (SandboxBuilder | Unset): Set only for a builder sandbox, which builds images and can keep the build
            cache.
        network_received_bytes (int | Unset): The bytes that the sandbox received from the network since the
            daemon connected to this run. Not set for a sandbox that does not
            run.
        network_sent_bytes (int | Unset): The bytes that the sandbox sent, as `network_received_bytes`.
        last_used_at (datetime.datetime | Unset): The last time that somebody or the agent used the sandbox. The
            daemon measures it about each 30 seconds. Not set for a sandbox
            that never ran.
        restart_policy (RestartPolicy | Unset): What the daemon does when it starts and the sandbox does not run, for
            example after a restart of the computer. `no`: the sandbox stays
            stopped. `unless-stopped`: the daemon starts the sandbox when it ran
            before and nobody stopped it.
        idle_timeout_seconds (int | Unset): The daemon stops the sandbox when nobody uses it for this time. Not set when
            the idle timeout is off.
        auto_remove (bool | Unset): The daemon removes the sandbox when it stops.
        pending (SandboxPending | Unset): Settings of an update that wait for the next start of the sandbox. A
            field that is not set does not change. `resources` has only the limits
            that change. `mounts` and `shadows` have the full new lists, and
            `shadow_files` has the items of the new `shadows` that are files.
        model (ModelServer | Unset): A model server for an agent: a server on the daemon host, for example
            Ollama, a server on the network, or OpenRouter.
        ask (bool | Unset): True when the agent session keeps the permission prompts of the agent.
        forked_from (ForkSource | Unset): The sandbox from which a fork comes. It can be gone.
        caches (SandboxCaches | Unset): The package caches of a sandbox. Not set for none.
        checkpoints (int | Unset): The number of checkpoints of the sandbox. Not set for none.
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
    agent_changed: bool | Unset = UNSET
    workspace: str | Unset = UNSET
    operation: str | Unset = UNSET
    error: str | Unset = UNSET
    repair: SandboxRepair | Unset = UNSET
    stop_reason: str | Unset = UNSET
    shadows: list[str] | Unset = UNSET
    shadow_files: list[str] | Unset = UNSET
    workdir: str | Unset = UNSET
    agent_args: list[str] | Unset = UNSET
    agent_config: bool | Unset = UNSET
    personal: bool | Unset = UNSET
    started_at: datetime.datetime | None | Unset = UNSET
    limited: list[str] | Unset = UNSET
    warnings: list[str] | Unset = UNSET
    disk_usage_bytes: int | Unset = UNSET
    disk_stop_bytes: int | Unset = UNSET
    memory_usage_bytes: int | Unset = UNSET
    memory_kill: MemoryKill | Unset = UNSET
    agent_session: AgentSession | Unset = UNSET
    agent_status: AgentStatus | Unset = UNSET
    services: list[str] | Unset = UNSET
    ports: list[Port] | Unset = UNSET
    accounts: SandboxAccounts | Unset = UNSET
    listening_ports: list[ListeningPort] | Unset = UNSET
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
    history_gap: str | Unset = UNSET
    kit: SandboxKitSummary | Unset = UNSET
    helper: SandboxHelper | Unset = UNSET
    builder: SandboxBuilder | Unset = UNSET
    network_received_bytes: int | Unset = UNSET
    network_sent_bytes: int | Unset = UNSET
    last_used_at: datetime.datetime | Unset = UNSET
    restart_policy: RestartPolicy | Unset = UNSET
    idle_timeout_seconds: int | Unset = UNSET
    auto_remove: bool | Unset = UNSET
    pending: SandboxPending | Unset = UNSET
    model: ModelServer | Unset = UNSET
    ask: bool | Unset = UNSET
    forked_from: ForkSource | Unset = UNSET
    caches: SandboxCaches | Unset = UNSET
    checkpoints: int | Unset = UNSET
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

        agent_changed = self.agent_changed

        workspace = self.workspace

        operation = self.operation

        error = self.error

        repair: str | Unset = UNSET
        if not isinstance(self.repair, Unset):
            repair = self.repair.value

        stop_reason = self.stop_reason

        shadows: list[str] | Unset = UNSET
        if not isinstance(self.shadows, Unset):
            shadows = self.shadows

        shadow_files: list[str] | Unset = UNSET
        if not isinstance(self.shadow_files, Unset):
            shadow_files = self.shadow_files

        workdir = self.workdir

        agent_args: list[str] | Unset = UNSET
        if not isinstance(self.agent_args, Unset):
            agent_args = self.agent_args

        agent_config = self.agent_config

        personal = self.personal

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

        disk_stop_bytes = self.disk_stop_bytes

        memory_usage_bytes = self.memory_usage_bytes

        memory_kill: dict[str, Any] | Unset = UNSET
        if not isinstance(self.memory_kill, Unset):
            memory_kill = self.memory_kill.to_dict()

        agent_session: dict[str, Any] | Unset = UNSET
        if not isinstance(self.agent_session, Unset):
            agent_session = self.agent_session.to_dict()

        agent_status: dict[str, Any] | Unset = UNSET
        if not isinstance(self.agent_status, Unset):
            agent_status = self.agent_status.to_dict()

        services: list[str] | Unset = UNSET
        if not isinstance(self.services, Unset):
            services = self.services

        ports: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.ports, Unset):
            ports = []
            for ports_item_data in self.ports:
                ports_item = ports_item_data.to_dict()
                ports.append(ports_item)

        accounts: dict[str, Any] | Unset = UNSET
        if not isinstance(self.accounts, Unset):
            accounts = self.accounts.to_dict()

        listening_ports: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.listening_ports, Unset):
            listening_ports = []
            for listening_ports_item_data in self.listening_ports:
                listening_ports_item = listening_ports_item_data.to_dict()
                listening_ports.append(listening_ports_item)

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

        history_gap = self.history_gap

        kit: dict[str, Any] | Unset = UNSET
        if not isinstance(self.kit, Unset):
            kit = self.kit.to_dict()

        helper: dict[str, Any] | Unset = UNSET
        if not isinstance(self.helper, Unset):
            helper = self.helper.to_dict()

        builder: dict[str, Any] | Unset = UNSET
        if not isinstance(self.builder, Unset):
            builder = self.builder.to_dict()

        network_received_bytes = self.network_received_bytes

        network_sent_bytes = self.network_sent_bytes

        last_used_at: str | Unset = UNSET
        if not isinstance(self.last_used_at, Unset):
            last_used_at = self.last_used_at.isoformat()

        restart_policy: str | Unset = UNSET
        if not isinstance(self.restart_policy, Unset):
            restart_policy = self.restart_policy.value

        idle_timeout_seconds = self.idle_timeout_seconds

        auto_remove = self.auto_remove

        pending: dict[str, Any] | Unset = UNSET
        if not isinstance(self.pending, Unset):
            pending = self.pending.to_dict()

        model: dict[str, Any] | Unset = UNSET
        if not isinstance(self.model, Unset):
            model = self.model.to_dict()

        ask = self.ask

        forked_from: dict[str, Any] | Unset = UNSET
        if not isinstance(self.forked_from, Unset):
            forked_from = self.forked_from.to_dict()

        caches: dict[str, Any] | Unset = UNSET
        if not isinstance(self.caches, Unset):
            caches = self.caches.to_dict()

        checkpoints = self.checkpoints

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
        if agent_changed is not UNSET:
            field_dict["agent_changed"] = agent_changed
        if workspace is not UNSET:
            field_dict["workspace"] = workspace
        if operation is not UNSET:
            field_dict["operation"] = operation
        if error is not UNSET:
            field_dict["error"] = error
        if repair is not UNSET:
            field_dict["repair"] = repair
        if stop_reason is not UNSET:
            field_dict["stop_reason"] = stop_reason
        if shadows is not UNSET:
            field_dict["shadows"] = shadows
        if shadow_files is not UNSET:
            field_dict["shadow_files"] = shadow_files
        if workdir is not UNSET:
            field_dict["workdir"] = workdir
        if agent_args is not UNSET:
            field_dict["agent_args"] = agent_args
        if agent_config is not UNSET:
            field_dict["agent_config"] = agent_config
        if personal is not UNSET:
            field_dict["personal"] = personal
        if started_at is not UNSET:
            field_dict["started_at"] = started_at
        if limited is not UNSET:
            field_dict["limited"] = limited
        if warnings is not UNSET:
            field_dict["warnings"] = warnings
        if disk_usage_bytes is not UNSET:
            field_dict["disk_usage_bytes"] = disk_usage_bytes
        if disk_stop_bytes is not UNSET:
            field_dict["disk_stop_bytes"] = disk_stop_bytes
        if memory_usage_bytes is not UNSET:
            field_dict["memory_usage_bytes"] = memory_usage_bytes
        if memory_kill is not UNSET:
            field_dict["memory_kill"] = memory_kill
        if agent_session is not UNSET:
            field_dict["agent_session"] = agent_session
        if agent_status is not UNSET:
            field_dict["agent_status"] = agent_status
        if services is not UNSET:
            field_dict["services"] = services
        if ports is not UNSET:
            field_dict["ports"] = ports
        if accounts is not UNSET:
            field_dict["accounts"] = accounts
        if listening_ports is not UNSET:
            field_dict["listening_ports"] = listening_ports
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
        if history_gap is not UNSET:
            field_dict["history_gap"] = history_gap
        if kit is not UNSET:
            field_dict["kit"] = kit
        if helper is not UNSET:
            field_dict["helper"] = helper
        if builder is not UNSET:
            field_dict["builder"] = builder
        if network_received_bytes is not UNSET:
            field_dict["network_received_bytes"] = network_received_bytes
        if network_sent_bytes is not UNSET:
            field_dict["network_sent_bytes"] = network_sent_bytes
        if last_used_at is not UNSET:
            field_dict["last_used_at"] = last_used_at
        if restart_policy is not UNSET:
            field_dict["restart_policy"] = restart_policy
        if idle_timeout_seconds is not UNSET:
            field_dict["idle_timeout_seconds"] = idle_timeout_seconds
        if auto_remove is not UNSET:
            field_dict["auto_remove"] = auto_remove
        if pending is not UNSET:
            field_dict["pending"] = pending
        if model is not UNSET:
            field_dict["model"] = model
        if ask is not UNSET:
            field_dict["ask"] = ask
        if forked_from is not UNSET:
            field_dict["forked_from"] = forked_from
        if caches is not UNSET:
            field_dict["caches"] = caches
        if checkpoints is not UNSET:
            field_dict["checkpoints"] = checkpoints

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.agent_session import AgentSession  # noqa: PLC0415
        from ..models.agent_status import AgentStatus  # noqa: PLC0415
        from ..models.clone_info import CloneInfo  # noqa: PLC0415
        from ..models.copied_files import CopiedFiles  # noqa: PLC0415
        from ..models.display_size import DisplaySize  # noqa: PLC0415
        from ..models.fork_source import ForkSource  # noqa: PLC0415
        from ..models.guard_info import GuardInfo  # noqa: PLC0415
        from ..models.listening_port import ListeningPort  # noqa: PLC0415
        from ..models.memory_kill import MemoryKill  # noqa: PLC0415
        from ..models.model_server import ModelServer  # noqa: PLC0415
        from ..models.mount import Mount  # noqa: PLC0415
        from ..models.port import Port  # noqa: PLC0415
        from ..models.resources import Resources  # noqa: PLC0415
        from ..models.review_info import ReviewInfo  # noqa: PLC0415
        from ..models.sandbox_accounts import SandboxAccounts  # noqa: PLC0415
        from ..models.sandbox_builder import SandboxBuilder  # noqa: PLC0415
        from ..models.sandbox_caches import SandboxCaches  # noqa: PLC0415
        from ..models.sandbox_helper import SandboxHelper  # noqa: PLC0415
        from ..models.sandbox_kit_summary import SandboxKitSummary  # noqa: PLC0415
        from ..models.sandbox_labels import SandboxLabels  # noqa: PLC0415
        from ..models.sandbox_pending import SandboxPending  # noqa: PLC0415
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

        agent_changed = d.pop("agent_changed", UNSET)

        workspace = d.pop("workspace", UNSET)

        operation = d.pop("operation", UNSET)

        error = d.pop("error", UNSET)

        _repair = d.pop("repair", UNSET)
        repair: SandboxRepair | Unset
        if isinstance(_repair, Unset):
            repair = UNSET
        else:
            repair = SandboxRepair(_repair)

        stop_reason = d.pop("stop_reason", UNSET)

        shadows = cast(list[str], d.pop("shadows", UNSET))

        shadow_files = cast(list[str], d.pop("shadow_files", UNSET))

        workdir = d.pop("workdir", UNSET)

        agent_args = cast(list[str], d.pop("agent_args", UNSET))

        agent_config = d.pop("agent_config", UNSET)

        personal = d.pop("personal", UNSET)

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

        disk_stop_bytes = d.pop("disk_stop_bytes", UNSET)

        memory_usage_bytes = d.pop("memory_usage_bytes", UNSET)

        _memory_kill = d.pop("memory_kill", UNSET)
        memory_kill: MemoryKill | Unset
        if isinstance(_memory_kill, Unset):
            memory_kill = UNSET
        else:
            memory_kill = MemoryKill.from_dict(_memory_kill)

        _agent_session = d.pop("agent_session", UNSET)
        agent_session: AgentSession | Unset
        if isinstance(_agent_session, Unset):
            agent_session = UNSET
        else:
            agent_session = AgentSession.from_dict(_agent_session)

        _agent_status = d.pop("agent_status", UNSET)
        agent_status: AgentStatus | Unset
        if isinstance(_agent_status, Unset):
            agent_status = UNSET
        else:
            agent_status = AgentStatus.from_dict(_agent_status)

        services = cast(list[str], d.pop("services", UNSET))

        _ports = d.pop("ports", UNSET)
        ports: list[Port] | Unset = UNSET
        if _ports is not UNSET:
            ports = []
            for ports_item_data in _ports:
                ports_item = Port.from_dict(ports_item_data)

                ports.append(ports_item)

        _accounts = d.pop("accounts", UNSET)
        accounts: SandboxAccounts | Unset
        if isinstance(_accounts, Unset):
            accounts = UNSET
        else:
            accounts = SandboxAccounts.from_dict(_accounts)

        _listening_ports = d.pop("listening_ports", UNSET)
        listening_ports: list[ListeningPort] | Unset = UNSET
        if _listening_ports is not UNSET:
            listening_ports = []
            for listening_ports_item_data in _listening_ports:
                listening_ports_item = ListeningPort.from_dict(listening_ports_item_data)

                listening_ports.append(listening_ports_item)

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

        history_gap = d.pop("history_gap", UNSET)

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

        _builder = d.pop("builder", UNSET)
        builder: SandboxBuilder | Unset
        if isinstance(_builder, Unset):
            builder = UNSET
        else:
            builder = SandboxBuilder.from_dict(_builder)

        network_received_bytes = d.pop("network_received_bytes", UNSET)

        network_sent_bytes = d.pop("network_sent_bytes", UNSET)

        _last_used_at = d.pop("last_used_at", UNSET)
        last_used_at: datetime.datetime | Unset
        if isinstance(_last_used_at, Unset):
            last_used_at = UNSET
        else:
            last_used_at = datetime.datetime.fromisoformat(_last_used_at)

        _restart_policy = d.pop("restart_policy", UNSET)
        restart_policy: RestartPolicy | Unset
        if isinstance(_restart_policy, Unset):
            restart_policy = UNSET
        else:
            restart_policy = RestartPolicy(_restart_policy)

        idle_timeout_seconds = d.pop("idle_timeout_seconds", UNSET)

        auto_remove = d.pop("auto_remove", UNSET)

        _pending = d.pop("pending", UNSET)
        pending: SandboxPending | Unset
        if isinstance(_pending, Unset):
            pending = UNSET
        else:
            pending = SandboxPending.from_dict(_pending)

        _model = d.pop("model", UNSET)
        model: ModelServer | Unset
        if isinstance(_model, Unset):
            model = UNSET
        else:
            model = ModelServer.from_dict(_model)

        ask = d.pop("ask", UNSET)

        _forked_from = d.pop("forked_from", UNSET)
        forked_from: ForkSource | Unset
        if isinstance(_forked_from, Unset):
            forked_from = UNSET
        else:
            forked_from = ForkSource.from_dict(_forked_from)

        _caches = d.pop("caches", UNSET)
        caches: SandboxCaches | Unset
        if isinstance(_caches, Unset):
            caches = UNSET
        else:
            caches = SandboxCaches.from_dict(_caches)

        checkpoints = d.pop("checkpoints", UNSET)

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
            agent_changed=agent_changed,
            workspace=workspace,
            operation=operation,
            error=error,
            repair=repair,
            stop_reason=stop_reason,
            shadows=shadows,
            shadow_files=shadow_files,
            workdir=workdir,
            agent_args=agent_args,
            agent_config=agent_config,
            personal=personal,
            started_at=started_at,
            limited=limited,
            warnings=warnings,
            disk_usage_bytes=disk_usage_bytes,
            disk_stop_bytes=disk_stop_bytes,
            memory_usage_bytes=memory_usage_bytes,
            memory_kill=memory_kill,
            agent_session=agent_session,
            agent_status=agent_status,
            services=services,
            ports=ports,
            accounts=accounts,
            listening_ports=listening_ports,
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
            history_gap=history_gap,
            kit=kit,
            helper=helper,
            builder=builder,
            network_received_bytes=network_received_bytes,
            network_sent_bytes=network_sent_bytes,
            last_used_at=last_used_at,
            restart_policy=restart_policy,
            idle_timeout_seconds=idle_timeout_seconds,
            auto_remove=auto_remove,
            pending=pending,
            model=model,
            ask=ask,
            forked_from=forked_from,
            caches=caches,
            checkpoints=checkpoints,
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
