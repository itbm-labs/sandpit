from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.restart_policy import RestartPolicy
from ..models.workspace_mode import WorkspaceMode
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.display_size import DisplaySize
    from ..models.kit_options import KitOptions
    from ..models.kit_ref_args import KitRefArgs
    from ..models.mount import Mount
    from ..models.resources import Resources
    from ..models.sandbox_create_env import SandboxCreateEnv
    from ..models.sandbox_create_labels import SandboxCreateLabels
    from ..models.ssh_agent_config import SSHAgentConfig


T = TypeVar("T", bound="SandboxCreate")


@_attrs_define
class SandboxCreate:
    """
    Attributes:
        agent (str): Agent name, for example `claude`, `codex`, `gemini`, `copilot`, `opencode`, `kiro`, `docker-agent`
            or `shell`.
        name (str | Unset): Sandbox name. The default is `<agent>-<workspace folder name>`.
        workspace (str | Unset): Absolute host path of the primary workspace. Empty for a mountless sandbox.
        mode (WorkspaceMode | Unset): `direct`, `mountless`, `clone` and `review` are available.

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
        template (str | Unset): Template image reference. The default comes from the agent. The
            short names `slim`, `docker` and `full` are the base templates
            of Sandpit, when the daemon has the function `base-templates`.
            A short name selects the base image of the official template of
            the agent. For the agent `shell`, it selects the template. When
            the request finds a sandbox that exists and whose base template
            has less than the short name asks for, the error is `conflict`.
        base_image (str | Unset): An image of your own that gets the files of the agent, for
            example the image of a dev container. The daemon makes the
            official template of the agent on this image, in the place of
            the base image of the settings. The value is a registry
            reference. An image that you imported needs no registry. It does
            not work with `template`. For the agent `shell`, it is the
            template. The daemon has the function `base-image`.
        backend (str | Unset): Backend name: `auto`, `gvisor`, `libkrun`, `vz`, `openvmm` or
            `microvm`. The default comes from the settings. `auto` selects
            the microVM backend of the host when it is available, and
            `gvisor` when it is not. `microvm` is the microVM backend of the
            host: `libkrun` on Linux, `vz` on macOS and `openvmm` on Windows.
        resources (Resources | Unset):
        mounts (list[Mount] | Unset):
        shadows (list[str] | Unset): Workspace-relative paths that get a sandbox-local folder, for example
            `node_modules`.
        ssh_agent (SSHAgentConfig | Unset): SSH agent forwarding for a sandbox. The settings are fixed when the
            sandbox is created. The guest gets `SSH_AUTH_SOCK`, and sees only the
            keys in `keys`. The private keys stay in the agent of the host.
        display (DisplaySize | Unset): The screen size of a virtual display, from 640x480 to 3840x2160.
        worktree (str | Unset): Make a Git worktree and a branch with this name on the host, and use it as the
            workspace.
        env (SandboxCreateEnv | Unset):
        agent_args (list[str] | Unset): Arguments for the command of the agent at each start. The sandbox
            keeps them. For the arguments of one run, use `agent_args` of
            `createExec`.
        start_agent (bool | Unset): False starts the sandbox with no agent session. `createExec`
            with `agent` starts the session later, for example with
            `agent_args` or `resume`. The next start of the sandbox starts
            the agent again. The default is true.
        allow_sensitive_folders (bool | Unset): Accept a workspace or a mount that is the home folder of the
            user, that holds it, or that has keys or logins. Without it,
            such a create gives `forbidden` with the reason
            `sensitive_folder`. The default is false.
        agent_config (bool | Unset): Share the configuration files of the user for the agent with the
            sandbox, read-only: the instructions, the skills, the commands
            and the subagents. Never a login, a hook, a plug-in or an MCP
            server. The default comes from the setting `agent_config`.
        personal (bool | Unset): Give the sandbox the personal setup of the settings (`personal`):
            the packages, the dotfiles, the shell, the Git identity and the
            environment values of the user. The default is true. A daemon
            with no personal setup ignores the value. The daemon has the
            function `personal`.
        labels (SandboxCreateLabels | Unset): Labels of the sandbox, for tools such as `sandpit env up`. A
            sandbox has at most 32 labels. A key has 1 to 128 characters:
            lower-case letters, digits, `.`, `_`, `/` and `-`, and it starts
            and ends with a letter or a digit. A value has at most 512 bytes
            of printable text.
        start (bool | Unset):  Default: True.
        kits (list[KitRefArgs] | Unset): The kits of the sandbox: the workload kit first, then the mixin
            kits. With mixin kits only, the built-in agent of the request
            takes the place of the workload kit, and the kits add to its
            template. Each reference is a registry reference or
            `oci-layout:PATH[:TAG]` on the daemon host. Build a kit folder
            first with `sandpit kit build`.
        reject_capabilities (list[str] | Unset): Optional capability types of the kits to turn off, for example `ssh-
            agent@1`.
        kit_options (KitOptions | Unset): Host values for some kit capabilities. Each host path needs the
            scope `admin`: `ssh_agent_socket`, `ssh_known_hosts`,
            `git_identity_config`, `docker_auth_config` and
            `skills_host_store`.
        mcp (bool | Unset): Give the sandbox the MCP gateway (`MCP_GATEWAY_URL`) when the
            setting `mcp.gateway` is on. False turns the gateway off for
            this sandbox.
             Default: True.
        restart_policy (RestartPolicy | Unset): What the daemon does when it starts and the sandbox does not run, for
            example after a restart of the computer. `no`: the sandbox stays
            stopped. `unless-stopped`: the daemon starts the sandbox when it ran
            before and nobody stopped it.
        idle_timeout_seconds (int | Unset): Stop the sandbox when nobody uses it for this time. 0, the
            default, turns it off. The smallest time is 60 seconds.
        auto_remove (bool | Unset): Remove the sandbox and its disk when it stops: after a stop, after
            the idle timeout, and when the agent ends. It stays when it stopped
            because of an error, and when it has changes of review mode that
            are not applied. It does not work with the restart policy
            `unless-stopped`.
             Default: False.
    """

    agent: str
    name: str | Unset = UNSET
    workspace: str | Unset = UNSET
    mode: WorkspaceMode | Unset = UNSET
    template: str | Unset = UNSET
    base_image: str | Unset = UNSET
    backend: str | Unset = UNSET
    resources: Resources | Unset = UNSET
    mounts: list[Mount] | Unset = UNSET
    shadows: list[str] | Unset = UNSET
    ssh_agent: SSHAgentConfig | Unset = UNSET
    display: DisplaySize | Unset = UNSET
    worktree: str | Unset = UNSET
    env: SandboxCreateEnv | Unset = UNSET
    agent_args: list[str] | Unset = UNSET
    start_agent: bool | Unset = UNSET
    allow_sensitive_folders: bool | Unset = UNSET
    agent_config: bool | Unset = UNSET
    personal: bool | Unset = UNSET
    labels: SandboxCreateLabels | Unset = UNSET
    start: bool | Unset = True
    kits: list[KitRefArgs] | Unset = UNSET
    reject_capabilities: list[str] | Unset = UNSET
    kit_options: KitOptions | Unset = UNSET
    mcp: bool | Unset = True
    restart_policy: RestartPolicy | Unset = UNSET
    idle_timeout_seconds: int | Unset = UNSET
    auto_remove: bool | Unset = False
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        agent = self.agent

        name = self.name

        workspace = self.workspace

        mode: str | Unset = UNSET
        if not isinstance(self.mode, Unset):
            mode = self.mode.value

        template = self.template

        base_image = self.base_image

        backend = self.backend

        resources: dict[str, Any] | Unset = UNSET
        if not isinstance(self.resources, Unset):
            resources = self.resources.to_dict()

        mounts: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.mounts, Unset):
            mounts = []
            for mounts_item_data in self.mounts:
                mounts_item = mounts_item_data.to_dict()
                mounts.append(mounts_item)

        shadows: list[str] | Unset = UNSET
        if not isinstance(self.shadows, Unset):
            shadows = self.shadows

        ssh_agent: dict[str, Any] | Unset = UNSET
        if not isinstance(self.ssh_agent, Unset):
            ssh_agent = self.ssh_agent.to_dict()

        display: dict[str, Any] | Unset = UNSET
        if not isinstance(self.display, Unset):
            display = self.display.to_dict()

        worktree = self.worktree

        env: dict[str, Any] | Unset = UNSET
        if not isinstance(self.env, Unset):
            env = self.env.to_dict()

        agent_args: list[str] | Unset = UNSET
        if not isinstance(self.agent_args, Unset):
            agent_args = self.agent_args

        start_agent = self.start_agent

        allow_sensitive_folders = self.allow_sensitive_folders

        agent_config = self.agent_config

        personal = self.personal

        labels: dict[str, Any] | Unset = UNSET
        if not isinstance(self.labels, Unset):
            labels = self.labels.to_dict()

        start = self.start

        kits: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.kits, Unset):
            kits = []
            for kits_item_data in self.kits:
                kits_item = kits_item_data.to_dict()
                kits.append(kits_item)

        reject_capabilities: list[str] | Unset = UNSET
        if not isinstance(self.reject_capabilities, Unset):
            reject_capabilities = self.reject_capabilities

        kit_options: dict[str, Any] | Unset = UNSET
        if not isinstance(self.kit_options, Unset):
            kit_options = self.kit_options.to_dict()

        mcp = self.mcp

        restart_policy: str | Unset = UNSET
        if not isinstance(self.restart_policy, Unset):
            restart_policy = self.restart_policy.value

        idle_timeout_seconds = self.idle_timeout_seconds

        auto_remove = self.auto_remove

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "agent": agent,
            }
        )
        if name is not UNSET:
            field_dict["name"] = name
        if workspace is not UNSET:
            field_dict["workspace"] = workspace
        if mode is not UNSET:
            field_dict["mode"] = mode
        if template is not UNSET:
            field_dict["template"] = template
        if base_image is not UNSET:
            field_dict["base_image"] = base_image
        if backend is not UNSET:
            field_dict["backend"] = backend
        if resources is not UNSET:
            field_dict["resources"] = resources
        if mounts is not UNSET:
            field_dict["mounts"] = mounts
        if shadows is not UNSET:
            field_dict["shadows"] = shadows
        if ssh_agent is not UNSET:
            field_dict["ssh_agent"] = ssh_agent
        if display is not UNSET:
            field_dict["display"] = display
        if worktree is not UNSET:
            field_dict["worktree"] = worktree
        if env is not UNSET:
            field_dict["env"] = env
        if agent_args is not UNSET:
            field_dict["agent_args"] = agent_args
        if start_agent is not UNSET:
            field_dict["start_agent"] = start_agent
        if allow_sensitive_folders is not UNSET:
            field_dict["allow_sensitive_folders"] = allow_sensitive_folders
        if agent_config is not UNSET:
            field_dict["agent_config"] = agent_config
        if personal is not UNSET:
            field_dict["personal"] = personal
        if labels is not UNSET:
            field_dict["labels"] = labels
        if start is not UNSET:
            field_dict["start"] = start
        if kits is not UNSET:
            field_dict["kits"] = kits
        if reject_capabilities is not UNSET:
            field_dict["reject_capabilities"] = reject_capabilities
        if kit_options is not UNSET:
            field_dict["kit_options"] = kit_options
        if mcp is not UNSET:
            field_dict["mcp"] = mcp
        if restart_policy is not UNSET:
            field_dict["restart_policy"] = restart_policy
        if idle_timeout_seconds is not UNSET:
            field_dict["idle_timeout_seconds"] = idle_timeout_seconds
        if auto_remove is not UNSET:
            field_dict["auto_remove"] = auto_remove

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.display_size import DisplaySize  # noqa: PLC0415
        from ..models.kit_options import KitOptions  # noqa: PLC0415
        from ..models.kit_ref_args import KitRefArgs  # noqa: PLC0415
        from ..models.mount import Mount  # noqa: PLC0415
        from ..models.resources import Resources  # noqa: PLC0415
        from ..models.sandbox_create_env import SandboxCreateEnv  # noqa: PLC0415
        from ..models.sandbox_create_labels import SandboxCreateLabels  # noqa: PLC0415
        from ..models.ssh_agent_config import SSHAgentConfig  # noqa: PLC0415

        d = dict(src_dict)
        agent = d.pop("agent")

        name = d.pop("name", UNSET)

        workspace = d.pop("workspace", UNSET)

        _mode = d.pop("mode", UNSET)
        mode: WorkspaceMode | Unset
        if isinstance(_mode, Unset):
            mode = UNSET
        else:
            mode = WorkspaceMode(_mode)

        template = d.pop("template", UNSET)

        base_image = d.pop("base_image", UNSET)

        backend = d.pop("backend", UNSET)

        _resources = d.pop("resources", UNSET)
        resources: Resources | Unset
        if isinstance(_resources, Unset):
            resources = UNSET
        else:
            resources = Resources.from_dict(_resources)

        _mounts = d.pop("mounts", UNSET)
        mounts: list[Mount] | Unset = UNSET
        if _mounts is not UNSET:
            mounts = []
            for mounts_item_data in _mounts:
                mounts_item = Mount.from_dict(mounts_item_data)

                mounts.append(mounts_item)

        shadows = cast(list[str], d.pop("shadows", UNSET))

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

        worktree = d.pop("worktree", UNSET)

        _env = d.pop("env", UNSET)
        env: SandboxCreateEnv | Unset
        if isinstance(_env, Unset):
            env = UNSET
        else:
            env = SandboxCreateEnv.from_dict(_env)

        agent_args = cast(list[str], d.pop("agent_args", UNSET))

        start_agent = d.pop("start_agent", UNSET)

        allow_sensitive_folders = d.pop("allow_sensitive_folders", UNSET)

        agent_config = d.pop("agent_config", UNSET)

        personal = d.pop("personal", UNSET)

        _labels = d.pop("labels", UNSET)
        labels: SandboxCreateLabels | Unset
        if isinstance(_labels, Unset):
            labels = UNSET
        else:
            labels = SandboxCreateLabels.from_dict(_labels)

        start = d.pop("start", UNSET)

        _kits = d.pop("kits", UNSET)
        kits: list[KitRefArgs] | Unset = UNSET
        if _kits is not UNSET:
            kits = []
            for kits_item_data in _kits:
                kits_item = KitRefArgs.from_dict(kits_item_data)

                kits.append(kits_item)

        reject_capabilities = cast(list[str], d.pop("reject_capabilities", UNSET))

        _kit_options = d.pop("kit_options", UNSET)
        kit_options: KitOptions | Unset
        if isinstance(_kit_options, Unset):
            kit_options = UNSET
        else:
            kit_options = KitOptions.from_dict(_kit_options)

        mcp = d.pop("mcp", UNSET)

        _restart_policy = d.pop("restart_policy", UNSET)
        restart_policy: RestartPolicy | Unset
        if isinstance(_restart_policy, Unset):
            restart_policy = UNSET
        else:
            restart_policy = RestartPolicy(_restart_policy)

        idle_timeout_seconds = d.pop("idle_timeout_seconds", UNSET)

        auto_remove = d.pop("auto_remove", UNSET)

        sandbox_create = cls(
            agent=agent,
            name=name,
            workspace=workspace,
            mode=mode,
            template=template,
            base_image=base_image,
            backend=backend,
            resources=resources,
            mounts=mounts,
            shadows=shadows,
            ssh_agent=ssh_agent,
            display=display,
            worktree=worktree,
            env=env,
            agent_args=agent_args,
            start_agent=start_agent,
            allow_sensitive_folders=allow_sensitive_folders,
            agent_config=agent_config,
            personal=personal,
            labels=labels,
            start=start,
            kits=kits,
            reject_capabilities=reject_capabilities,
            kit_options=kit_options,
            mcp=mcp,
            restart_policy=restart_policy,
            idle_timeout_seconds=idle_timeout_seconds,
            auto_remove=auto_remove,
        )

        sandbox_create.additional_properties = d
        return sandbox_create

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
