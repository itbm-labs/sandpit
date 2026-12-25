from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.package_cache_name import PackageCacheName
from ..models.package_cache_scope import PackageCacheScope
from ..models.restart_policy import RestartPolicy
from ..models.sandbox_create_pull import SandboxCreatePull
from ..models.workspace_mode import WorkspaceMode
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.builder_create import BuilderCreate
    from ..models.display_size import DisplaySize
    from ..models.kit_options import KitOptions
    from ..models.kit_ref_args import KitRefArgs
    from ..models.model_server import ModelServer
    from ..models.mount import Mount
    from ..models.port import Port
    from ..models.resources import Resources
    from ..models.sandbox_create_accounts import SandboxCreateAccounts
    from ..models.sandbox_create_env import SandboxCreateEnv
    from ..models.sandbox_create_labels import SandboxCreateLabels
    from ..models.ssh_agent_config import SSHAgentConfig


T = TypeVar("T", bound="SandboxCreate")


@_attrs_define
class SandboxCreate:
    """
    Attributes:
        agent (str): Agent name, for example `claude`, `codex`, `gemini`, `antigravity`, `copilot`, `cursor`,
            `opencode`, `pi`, `goose`, `grok`, `droid`, `kiro`, `docker-agent` or `shell`, or an agent of the user
            (`listAgents`).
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
        shadows (list[str] | Unset): Workspace-relative paths that get a sandbox-local folder or file, for example
            `node_modules` or `.env`. The type comes from the host. With the suffix `:file`, the path is a file, also when
            the host does not have it. An item with `*`, `?` or `[` that is not a path of the host is a pattern with the
            syntax of `.gitignore`, for example `.env*`. The sandbox gets each path that matches at the create.
        caches (list[PackageCacheName] | Unset): The package managers that keep their downloads in a cache on the
            host. The caches are fixed at create. A sandbox with kits cannot
            have package caches. Each sandbox that shares a cache can change
            its files, so code in one sandbox can change a package that
            another sandbox uses.
        cache_scope (PackageCacheScope | Unset): The sandboxes that share a package cache. `project` (the default):
            the sandboxes of the same workspace folder or of the same Git
            repository with its worktrees. `all`: each sandbox with this scope.
        ssh_agent (SSHAgentConfig | Unset): SSH agent forwarding for a sandbox. The settings are fixed when the
            sandbox is created. The guest gets `SSH_AUTH_SOCK`, and sees only the
            keys in `keys`. The private keys stay in the agent of the host.
        display (DisplaySize | Unset): The screen size of a virtual display, from 640x480 to 3840x2160.
        worktree (str | Unset): Make a Git worktree and a branch with this name on the host, and
            use it as the workspace. The folder is
            `REPOSITORY.worktrees/BRANCH`, next to the main work tree. A
            worktree that has the branch is used as it is.
        worktree_from (str | Unset): The commit, the branch or the tag at which the new branch of
            `worktree` starts. The default is the `HEAD` of `workspace`. When
            the branch exists, it must contain the commit.
        include (list[str] | Unset): Files of the workspace that Git does not track, for the new clone
            (mode `clone`) or the new `worktree`. Each item is a pattern in
            the syntax of `.gitignore`, for example `.env`. A clone and a new
            worktree always get the ignored files that the file
            `.worktreeinclude` of the repository selects.
        include_uncommitted (bool | Unset): Copy the changes of the workspace that are not committed into the
            new clone or the new `worktree`: the changed files, and the new
            files that Git does not ignore. Files that you deleted are also
            deleted there. When it is false, a sandbox in the mode `clone`
            gets a warning with the names of these files.
        clone_origin (bool | Unset): Give the clone the remote `origin` of the host repository, with no
            credentials in the URL. Only for the mode `clone`. The default is
            the setting `clone.origin`.
        env (SandboxCreateEnv | Unset):
        agent_args (list[str] | Unset): Arguments for the command of the agent at each start. The sandbox
            keeps them. For the arguments of one run, use `agent_args` of
            `createExec`.
        ports (list[Port] | Unset): Guest ports to publish on the host, as for `POST
            /v1/sandboxes/{id}/ports`. The daemon reserves the host ports
            before it pulls the template, so a host port that is in use
            fails the create at once. With `host_port` 0, the daemon selects
            a free host port. When the request finds a sandbox that exists,
            the daemon publishes the ports that are missing.
        workdir (str | Unset): The folder where the agent, and the commands with no folder,
            start: an absolute path in the sandbox, or a path in the
            workspace, for example `packages/api`. The default is the
            workspace. A folder of the host must exist. The sandbox makes
            another folder that does not exist. This value does not change
            after the create.
        pull (SandboxCreatePull | Unset): When the daemon pulls the template. `missing` pulls it when the
            host does not have it. `always` pulls it each time, and the
            create fails when the pull fails. `never` does not pull it: the
            create fails with `not_found` when the host does not have it.
            The daemon makes an official agent template, so `always` does
            not make it again, and `never` needs it on the host. For an
            agent file with install lines, the value is for the base image,
            when the daemon makes the template. A sandbox with kits has no
            pull policy, and a request that finds a sandbox that exists
            pulls nothing.
             Default: SandboxCreatePull.MISSING.
        allow_network (list[str] | Unset): Hosts that the sandbox can connect to, as in a network rule, for
            example `api.example.com`, `*.example.com` or
            `10.1.2.3:22`. The daemon adds one policy rule for each host,
            with the scope of the sandbox and the source `user`, before the
            first start. For a sandbox that exists, it adds the rules that
            are missing. This field needs the `admin` scope, as a policy
            rule does.
        deny_network (list[str] | Unset): Hosts that the sandbox cannot connect to. The daemon adds the
            policy rules as for `allow_network`. A deny rule needs no
            `admin` scope here, because it only takes access away.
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
        accounts (SandboxCreateAccounts | Unset): The accounts of the sandbox: the key is a credential service, and
            the value is the name of an account. The sandbox then uses the
            secret of the scope `account_<name>` for the service, and never
            the global secret. A secret of the scope of the sandbox still
            comes first. The secret must exist. The accounts are fixed at
            create.
        credentials (bool | Unset): Give the sandbox the credential services of its agent and the
            custom secrets. With false, the sandbox gets no placeholder,
            and the gateway adds no secret to its requests. This value does
            not change after the create. It does not change the credentials
            of the kits.
             Default: True.
        builder (BuilderCreate | Unset): Makes the sandbox a builder sandbox for one build of an image. The
            client has a lease on it. When the client does not renew the lease in
            time (`renewLease`), the daemon ends the build. End the lease with
            `releaseBuilder`.
        restart_policy (RestartPolicy | Unset): What the daemon does when it starts and the sandbox does not run, for
            example after a restart of the computer. `no`: the sandbox stays
            stopped. `unless-stopped`: the daemon starts the sandbox when it ran
            before and nobody stopped it.
        idle_timeout_seconds (int | Unset): Stop the sandbox when nobody uses it for this time. 0, the
            default, turns it off. The smallest time is 60 seconds.
        auto_remove (bool | Unset): Remove the sandbox and its disk when it stops: after a stop, after
            the idle timeout, and when the agent ends. It stays when it stopped
            because of an error, when it has changes of review mode that are
            not applied, and when it has work of clone mode that is not on the
            host. It does not work with the restart policy `unless-stopped`.
             Default: False.
        model (ModelServer | Unset): A model server for an agent: a server on the daemon host, for example
            Ollama, a server on the network, or OpenRouter.
        ask (bool | Unset): Keep the permission prompts of the agent in its agent session.
            With no `ask`, a new sandbox gets the value of the setting
            `agent_ask`, and a sandbox that exists keeps its value. A create
            that uses a stopped sandbox changes the value.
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
    caches: list[PackageCacheName] | Unset = UNSET
    cache_scope: PackageCacheScope | Unset = UNSET
    ssh_agent: SSHAgentConfig | Unset = UNSET
    display: DisplaySize | Unset = UNSET
    worktree: str | Unset = UNSET
    worktree_from: str | Unset = UNSET
    include: list[str] | Unset = UNSET
    include_uncommitted: bool | Unset = UNSET
    clone_origin: bool | Unset = UNSET
    env: SandboxCreateEnv | Unset = UNSET
    agent_args: list[str] | Unset = UNSET
    ports: list[Port] | Unset = UNSET
    workdir: str | Unset = UNSET
    pull: SandboxCreatePull | Unset = SandboxCreatePull.MISSING
    allow_network: list[str] | Unset = UNSET
    deny_network: list[str] | Unset = UNSET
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
    accounts: SandboxCreateAccounts | Unset = UNSET
    credentials: bool | Unset = True
    builder: BuilderCreate | Unset = UNSET
    restart_policy: RestartPolicy | Unset = UNSET
    idle_timeout_seconds: int | Unset = UNSET
    auto_remove: bool | Unset = False
    model: ModelServer | Unset = UNSET
    ask: bool | Unset = UNSET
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

        caches: list[str] | Unset = UNSET
        if not isinstance(self.caches, Unset):
            caches = []
            for caches_item_data in self.caches:
                caches_item = caches_item_data.value
                caches.append(caches_item)

        cache_scope: str | Unset = UNSET
        if not isinstance(self.cache_scope, Unset):
            cache_scope = self.cache_scope.value

        ssh_agent: dict[str, Any] | Unset = UNSET
        if not isinstance(self.ssh_agent, Unset):
            ssh_agent = self.ssh_agent.to_dict()

        display: dict[str, Any] | Unset = UNSET
        if not isinstance(self.display, Unset):
            display = self.display.to_dict()

        worktree = self.worktree

        worktree_from = self.worktree_from

        include: list[str] | Unset = UNSET
        if not isinstance(self.include, Unset):
            include = self.include

        include_uncommitted = self.include_uncommitted

        clone_origin = self.clone_origin

        env: dict[str, Any] | Unset = UNSET
        if not isinstance(self.env, Unset):
            env = self.env.to_dict()

        agent_args: list[str] | Unset = UNSET
        if not isinstance(self.agent_args, Unset):
            agent_args = self.agent_args

        ports: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.ports, Unset):
            ports = []
            for ports_item_data in self.ports:
                ports_item = ports_item_data.to_dict()
                ports.append(ports_item)

        workdir = self.workdir

        pull: str | Unset = UNSET
        if not isinstance(self.pull, Unset):
            pull = self.pull.value

        allow_network: list[str] | Unset = UNSET
        if not isinstance(self.allow_network, Unset):
            allow_network = self.allow_network

        deny_network: list[str] | Unset = UNSET
        if not isinstance(self.deny_network, Unset):
            deny_network = self.deny_network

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

        accounts: dict[str, Any] | Unset = UNSET
        if not isinstance(self.accounts, Unset):
            accounts = self.accounts.to_dict()

        credentials = self.credentials

        builder: dict[str, Any] | Unset = UNSET
        if not isinstance(self.builder, Unset):
            builder = self.builder.to_dict()

        restart_policy: str | Unset = UNSET
        if not isinstance(self.restart_policy, Unset):
            restart_policy = self.restart_policy.value

        idle_timeout_seconds = self.idle_timeout_seconds

        auto_remove = self.auto_remove

        model: dict[str, Any] | Unset = UNSET
        if not isinstance(self.model, Unset):
            model = self.model.to_dict()

        ask = self.ask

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
        if caches is not UNSET:
            field_dict["caches"] = caches
        if cache_scope is not UNSET:
            field_dict["cache_scope"] = cache_scope
        if ssh_agent is not UNSET:
            field_dict["ssh_agent"] = ssh_agent
        if display is not UNSET:
            field_dict["display"] = display
        if worktree is not UNSET:
            field_dict["worktree"] = worktree
        if worktree_from is not UNSET:
            field_dict["worktree_from"] = worktree_from
        if include is not UNSET:
            field_dict["include"] = include
        if include_uncommitted is not UNSET:
            field_dict["include_uncommitted"] = include_uncommitted
        if clone_origin is not UNSET:
            field_dict["clone_origin"] = clone_origin
        if env is not UNSET:
            field_dict["env"] = env
        if agent_args is not UNSET:
            field_dict["agent_args"] = agent_args
        if ports is not UNSET:
            field_dict["ports"] = ports
        if workdir is not UNSET:
            field_dict["workdir"] = workdir
        if pull is not UNSET:
            field_dict["pull"] = pull
        if allow_network is not UNSET:
            field_dict["allow_network"] = allow_network
        if deny_network is not UNSET:
            field_dict["deny_network"] = deny_network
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
        if accounts is not UNSET:
            field_dict["accounts"] = accounts
        if credentials is not UNSET:
            field_dict["credentials"] = credentials
        if builder is not UNSET:
            field_dict["builder"] = builder
        if restart_policy is not UNSET:
            field_dict["restart_policy"] = restart_policy
        if idle_timeout_seconds is not UNSET:
            field_dict["idle_timeout_seconds"] = idle_timeout_seconds
        if auto_remove is not UNSET:
            field_dict["auto_remove"] = auto_remove
        if model is not UNSET:
            field_dict["model"] = model
        if ask is not UNSET:
            field_dict["ask"] = ask

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.builder_create import BuilderCreate  # noqa: PLC0415
        from ..models.display_size import DisplaySize  # noqa: PLC0415
        from ..models.kit_options import KitOptions  # noqa: PLC0415
        from ..models.kit_ref_args import KitRefArgs  # noqa: PLC0415
        from ..models.model_server import ModelServer  # noqa: PLC0415
        from ..models.mount import Mount  # noqa: PLC0415
        from ..models.port import Port  # noqa: PLC0415
        from ..models.resources import Resources  # noqa: PLC0415
        from ..models.sandbox_create_accounts import SandboxCreateAccounts  # noqa: PLC0415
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

        _caches = d.pop("caches", UNSET)
        caches: list[PackageCacheName] | Unset = UNSET
        if _caches is not UNSET:
            caches = []
            for caches_item_data in _caches:
                caches_item = PackageCacheName(caches_item_data)

                caches.append(caches_item)

        _cache_scope = d.pop("cache_scope", UNSET)
        cache_scope: PackageCacheScope | Unset
        if isinstance(_cache_scope, Unset):
            cache_scope = UNSET
        else:
            cache_scope = PackageCacheScope(_cache_scope)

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

        worktree_from = d.pop("worktree_from", UNSET)

        include = cast(list[str], d.pop("include", UNSET))

        include_uncommitted = d.pop("include_uncommitted", UNSET)

        clone_origin = d.pop("clone_origin", UNSET)

        _env = d.pop("env", UNSET)
        env: SandboxCreateEnv | Unset
        if isinstance(_env, Unset):
            env = UNSET
        else:
            env = SandboxCreateEnv.from_dict(_env)

        agent_args = cast(list[str], d.pop("agent_args", UNSET))

        _ports = d.pop("ports", UNSET)
        ports: list[Port] | Unset = UNSET
        if _ports is not UNSET:
            ports = []
            for ports_item_data in _ports:
                ports_item = Port.from_dict(ports_item_data)

                ports.append(ports_item)

        workdir = d.pop("workdir", UNSET)

        _pull = d.pop("pull", UNSET)
        pull: SandboxCreatePull | Unset
        if isinstance(_pull, Unset):
            pull = UNSET
        else:
            pull = SandboxCreatePull(_pull)

        allow_network = cast(list[str], d.pop("allow_network", UNSET))

        deny_network = cast(list[str], d.pop("deny_network", UNSET))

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

        _accounts = d.pop("accounts", UNSET)
        accounts: SandboxCreateAccounts | Unset
        if isinstance(_accounts, Unset):
            accounts = UNSET
        else:
            accounts = SandboxCreateAccounts.from_dict(_accounts)

        credentials = d.pop("credentials", UNSET)

        _builder = d.pop("builder", UNSET)
        builder: BuilderCreate | Unset
        if isinstance(_builder, Unset):
            builder = UNSET
        else:
            builder = BuilderCreate.from_dict(_builder)

        _restart_policy = d.pop("restart_policy", UNSET)
        restart_policy: RestartPolicy | Unset
        if isinstance(_restart_policy, Unset):
            restart_policy = UNSET
        else:
            restart_policy = RestartPolicy(_restart_policy)

        idle_timeout_seconds = d.pop("idle_timeout_seconds", UNSET)

        auto_remove = d.pop("auto_remove", UNSET)

        _model = d.pop("model", UNSET)
        model: ModelServer | Unset
        if isinstance(_model, Unset):
            model = UNSET
        else:
            model = ModelServer.from_dict(_model)

        ask = d.pop("ask", UNSET)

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
            caches=caches,
            cache_scope=cache_scope,
            ssh_agent=ssh_agent,
            display=display,
            worktree=worktree,
            worktree_from=worktree_from,
            include=include,
            include_uncommitted=include_uncommitted,
            clone_origin=clone_origin,
            env=env,
            agent_args=agent_args,
            ports=ports,
            workdir=workdir,
            pull=pull,
            allow_network=allow_network,
            deny_network=deny_network,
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
            accounts=accounts,
            credentials=credentials,
            builder=builder,
            restart_policy=restart_policy,
            idle_timeout_seconds=idle_timeout_seconds,
            auto_remove=auto_remove,
            model=model,
            ask=ask,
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
