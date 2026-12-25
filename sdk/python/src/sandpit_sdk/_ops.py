"""The requests of the helpers of Client and AsyncClient.

Each function returns a Call: the arguments of the request, made by the
generated code, and the parser of the answer. Client and AsyncClient send
the same calls, so the two clients do the same work.
"""

from __future__ import annotations

import datetime
import io
from collections.abc import Callable, Iterable, Mapping, Sequence
from dataclasses import dataclass
from typing import Any, Generic, TypeVar, cast

from ._generated.api.agents import add_agent as _add_agent
from ._generated.api.agents import check_model as _check_model
from ._generated.api.agents import get_agent as _get_agent
from ._generated.api.agents import list_agents as _list_agents
from ._generated.api.agents import remove_agent as _remove_agent
from ._generated.api.agents import update_agent as _update_agent
from ._generated.api.approvals import answer_approval as _answer_approval
from ._generated.api.approvals import list_approvals as _list_approvals
from ._generated.api.checkpoints import create_checkpoint as _create_checkpoint
from ._generated.api.checkpoints import delete_checkpoint as _delete_checkpoint
from ._generated.api.checkpoints import diff_checkpoint as _diff_checkpoint
from ._generated.api.checkpoints import fork_sandbox as _fork_sandbox
from ._generated.api.checkpoints import get_checkpoint as _get_checkpoint
from ._generated.api.checkpoints import list_checkpoints as _list_checkpoints
from ._generated.api.checkpoints import restore_checkpoint as _restore_checkpoint
from ._generated.api.execs import create_exec as _create_exec
from ._generated.api.execs import get_exec as _get_exec
from ._generated.api.files import apply_sandbox_changes as _apply_sandbox_changes
from ._generated.api.files import get_sandbox_diff as _get_sandbox_diff
from ._generated.api.files import get_sandbox_patch as _get_sandbox_patch
from ._generated.api.files import post_sandbox_patch as _post_sandbox_patch
from ._generated.api.guard import accept_guard_alert as _accept_guard_alert
from ._generated.api.guard import check_sandbox_guards as _check_sandbox_guards
from ._generated.api.guard import delete_guard_alert as _delete_guard_alert
from ._generated.api.guard import get_guard_alert as _get_guard_alert
from ._generated.api.guard import list_guard_alerts as _list_guard_alerts
from ._generated.api.guard import restore_guard_alert as _restore_guard_alert
from ._generated.api.history import get_history_files as _get_history_files
from ._generated.api.history import get_history_transcript as _get_history_transcript
from ._generated.api.history import list_history as _list_history
from ._generated.api.history import remove_history as _remove_history
from ._generated.api.history import restore_history as _restore_history
from ._generated.api.kits import delete_kit_grant as _delete_kit_grant
from ._generated.api.kits import get_sandbox_kit as _get_sandbox_kit
from ._generated.api.kits import inspect_kit as _inspect_kit
from ._generated.api.kits import list_host_mounts as _list_host_mounts
from ._generated.api.kits import list_kit_grants as _list_kit_grants
from ._generated.api.kits import list_kits as _list_kits
from ._generated.api.kits import list_volumes as _list_volumes
from ._generated.api.kits import pull_kit as _pull_kit
from ._generated.api.kits import put_kit_grant as _put_kit_grant
from ._generated.api.kits import recreate_sandbox as _recreate_sandbox
from ._generated.api.kits import remove_host_mount as _remove_host_mount
from ._generated.api.kits import remove_kit as _remove_kit
from ._generated.api.kits import remove_volume as _remove_volume
from ._generated.api.mcp import approve_mcp_server as _approve_mcp_server
from ._generated.api.mcp import delete_mcp_login as _delete_mcp_login
from ._generated.api.mcp import delete_mcp_server as _delete_mcp_server
from ._generated.api.mcp import get_mcp_server as _get_mcp_server
from ._generated.api.mcp import get_sandbox_mcp as _get_sandbox_mcp
from ._generated.api.mcp import list_mcp_servers as _list_mcp_servers
from ._generated.api.mcp import put_mcp_server as _put_mcp_server
from ._generated.api.mcp import start_mcp_login as _start_mcp_login
from ._generated.api.operations import cancel_operation as _cancel_operation
from ._generated.api.operations import get_operation as _get_operation
from ._generated.api.operations import submit_operation_code as _submit_operation_code
from ._generated.api.org import get_org_policy as _get_org_policy
from ._generated.api.org import reload_org_policy as _reload_org_policy
from ._generated.api.policy import check_policy as _check_policy
from ._generated.api.policy import create_policy_rule as _create_policy_rule
from ._generated.api.policy import delete_policy_rules as _delete_policy_rules
from ._generated.api.policy import get_policy as _get_policy
from ._generated.api.policy import get_policy_log as _get_policy_log
from ._generated.api.policy import get_policy_log_ocsf as _get_policy_log_ocsf
from ._generated.api.policy import list_policy_connections as _list_policy_connections
from ._generated.api.policy import list_policy_groups as _list_policy_groups
from ._generated.api.policy import list_policy_rules as _list_policy_rules
from ._generated.api.policy import update_policy as _update_policy
from ._generated.api.ports import list_ports as _list_ports
from ._generated.api.ports import publish_port as _publish_port
from ._generated.api.ports import unpublish_port as _unpublish_port
from ._generated.api.remote import check_sandbox_import as _check_sandbox_import
from ._generated.api.remote import create_tls_client as _create_tls_client
from ._generated.api.remote import create_token as _create_token
from ._generated.api.remote import delete_token as _delete_token
from ._generated.api.remote import export_sandbox as _export_sandbox
from ._generated.api.remote import get_remote_access as _get_remote_access
from ._generated.api.remote import get_sandbox_export_manifest as _get_sandbox_export_manifest
from ._generated.api.remote import import_sandbox as _import_sandbox
from ._generated.api.remote import list_tokens as _list_tokens
from ._generated.api.sandboxes import check_sandbox_clone as _check_sandbox_clone
from ._generated.api.sandboxes import create_sandbox as _create_sandbox
from ._generated.api.sandboxes import delete_sandbox as _delete_sandbox
from ._generated.api.sandboxes import get_sandbox as _get_sandbox
from ._generated.api.sandboxes import get_sandbox_display as _get_sandbox_display
from ._generated.api.sandboxes import get_sandbox_logs as _get_sandbox_logs
from ._generated.api.sandboxes import get_sandbox_ssh as _get_sandbox_ssh
from ._generated.api.sandboxes import list_sandboxes as _list_sandboxes
from ._generated.api.sandboxes import release_builder as _release_builder
from ._generated.api.sandboxes import renew_lease as _renew_lease
from ._generated.api.sandboxes import restart_sandbox as _restart_sandbox
from ._generated.api.sandboxes import start_sandbox as _start_sandbox
from ._generated.api.sandboxes import stop_sandbox as _stop_sandbox
from ._generated.api.sandboxes import update_sandbox as _update_sandbox
from ._generated.api.secrets import delete_secret as _delete_secret
from ._generated.api.secrets import list_secret_helper_keys as _list_secret_helper_keys
from ._generated.api.secrets import list_secret_helpers as _list_secret_helpers
from ._generated.api.secrets import list_secrets as _list_secrets
from ._generated.api.secrets import list_services as _list_services
from ._generated.api.secrets import put_secret as _put_secret
from ._generated.api.secrets import put_secret_helper as _put_secret_helper
from ._generated.api.secrets import start_secret_login as _start_secret_login
from ._generated.api.secrets import verify_secret as _verify_secret
from ._generated.api.skills import add_skill as _add_skill
from ._generated.api.skills import delete_skill as _delete_skill
from ._generated.api.skills import list_skills as _list_skills
from ._generated.api.system import change_settings as _change_settings
from ._generated.api.system import clear_build_cache as _clear_build_cache
from ._generated.api.system import clear_mirror as _clear_mirror
from ._generated.api.system import get_daemon_profile as _get_daemon_profile
from ._generated.api.system import get_daemon_settings as _get_daemon_settings
from ._generated.api.system import get_disk_usage as _get_disk_usage
from ._generated.api.system import get_health as _get_health
from ._generated.api.system import get_system_info as _get_system_info
from ._generated.api.system import list_driver_plugins as _list_driver_plugins
from ._generated.api.system import list_event_sinks as _list_event_sinks
from ._generated.api.system import list_package_caches as _list_package_caches
from ._generated.api.system import list_settings as _list_settings
from ._generated.api.system import put_event_sink_credential as _put_event_sink_credential
from ._generated.api.system import reload_daemon as _reload_daemon
from ._generated.api.system import remove_package_cache as _remove_package_cache
from ._generated.api.system import set_log_level as _set_log_level
from ._generated.api.system import shutdown_daemon as _shutdown_daemon
from ._generated.api.system import update_daemon_settings as _update_daemon_settings
from ._generated.api.tasks import create_sandbox_branch as _create_sandbox_branch
from ._generated.api.tasks import create_task as _create_task
from ._generated.api.tasks import delete_task as _delete_task
from ._generated.api.tasks import get_task as _get_task
from ._generated.api.tasks import get_task_diff as _get_task_diff
from ._generated.api.tasks import get_task_log as _get_task_log
from ._generated.api.tasks import list_tasks as _list_tasks
from ._generated.api.tasks import pick_task_attempt as _pick_task_attempt
from ._generated.api.tasks import stop_task as _stop_task
from ._generated.api.templates import delete_template as _delete_template
from ._generated.api.templates import export_template as _export_template
from ._generated.api.templates import import_template as _import_template
from ._generated.api.templates import list_templates as _list_templates
from ._generated.api.templates import prune_templates as _prune_templates
from ._generated.api.templates import pull_template as _pull_template
from ._generated.api.templates import push_template as _push_template
from ._generated.api.templates import save_template as _save_template
from ._generated.api.usage import delete_sandbox_budget as _delete_sandbox_budget
from ._generated.api.usage import get_sandbox_budget as _get_sandbox_budget
from ._generated.api.usage import get_usage as _get_usage
from ._generated.api.usage import put_sandbox_budget as _put_sandbox_budget
from ._generated.models import (
    AgentAdd,
    AgentInfo,
    AgentUpdate,
    Approval,
    ApprovalAnswer,
    Budget,
    BudgetStatus,
    BuildCacheClear,
    BuilderLease,
    BuilderRelease,
    Checkpoint,
    CheckpointCreate,
    CheckpointDiff,
    CheckpointList,
    CheckpointPart,
    CheckpointRestore,
    CustomSecretSpec,
    DaemonSettings,
    DaemonSettingsUpdate,
    DiskUsage,
    DriverPlugin,
    DriverPluginList,
    EventSink,
    EventSinkCredential,
    EventSinkList,
    Exec,
    ExecCreate,
    ExportSandboxDisk,
    GetDaemonProfileKind,
    GetPolicyLogDecision,
    GetPolicyLogOcsfDecision,
    GuardAlert,
    GuardChange,
    Health,
    HistoryEntry,
    HistoryList,
    HistoryRestore,
    HostMount,
    HostMountList,
    ImportTemplateFormat,
    Kit,
    KitGrant,
    KitGrantList,
    KitGrantRequest,
    KitInspection,
    KitInspectRequest,
    KitList,
    KitPull,
    LoginCode,
    LogLevelSettings,
    McpLoginRequest,
    McpServer,
    McpServerList,
    McpServerSpec,
    MirrorClear,
    ModelCheck,
    ModelCheckResult,
    NetworkConnection,
    NetworkRecord,
    Operation,
    OrgPolicy,
    PackageCache,
    PackageCacheList,
    Policy,
    PolicyCheckRequest,
    PolicyCheckResult,
    PolicyGroup,
    PolicyRule,
    PolicyRuleCreate,
    PolicyUpdate,
    Port,
    ReloadResult,
    RemoteAccess,
    ReviewApply,
    ReviewApplyResult,
    ReviewDiff,
    ReviewExpect,
    ReviewPatch,
    Sandbox,
    SandboxBranch,
    SandboxBranchCreate,
    SandboxBundleManifest,
    SandboxCreate,
    SandboxDisplay,
    SandboxFork,
    SandboxImportCheck,
    SandboxImportPlan,
    SandboxKit,
    SandboxLogSource,
    SandboxMcp,
    SandboxRecreate,
    SandboxUpdate,
    Secret,
    SecretHelper,
    SecretHelperKey,
    SecretHelperKeyList,
    SecretHelperList,
    SecretHelperRef,
    SecretLoginRequest,
    SecretValue,
    SecretVerification,
    Service,
    SettingsChange,
    SettingsChangeResult,
    SettingsList,
    ShutdownResult,
    Skill,
    SkillList,
    SkillScope,
    SSHEndpoint,
    SystemInfo,
    Task,
    TaskCreate,
    TaskList,
    TaskPick,
    Template,
    TemplatePrune,
    TemplatePruneResult,
    TemplatePull,
    TemplatePush,
    TemplateSave,
    TLSClientBundle,
    TLSClientCreate,
    Token,
    TokenCreate,
    TokenCreated,
    TokenList,
    UsageGroup,
    UsageReport,
    Volume,
    VolumeList,
)
from ._generated.types import UNSET, File, Unset

T = TypeVar("T")
M = TypeVar("M")


@dataclass(frozen=True)
class Call(Generic[T]):
    """A request of a helper and the parser of its answer."""

    kwargs: dict[str, Any]
    """The arguments of the request: method, url, params, json, content and headers."""
    status: int | None
    """The status of a success. None accepts each 2xx status and reads no body."""
    parse: Callable[[Any], T]
    """The parser of the JSON value of the answer."""


def model(cls: type[M], value: object) -> M:
    """Return value as an object of the generated class cls.

    value is an object of cls, or a mapping with the JSON fields of cls.
    """
    if isinstance(value, cls):
        return value
    if isinstance(value, Mapping):
        try:
            made: M = cast(Any, cls).from_dict(dict(value))
        except KeyError as err:
            raise ValueError(f"the {cls.__name__} value has no field {err.args[0]!r}") from None
        except (TypeError, ValueError, AttributeError):
            # The text of these errors can hold a field value. Do not show it.
            raise ValueError(f"the {cls.__name__} value has a field of the wrong type") from None
        return made
    raise TypeError(f"want a {cls.__name__} or a mapping of its JSON fields, not {type(value).__name__}")


def _u(v: T | None) -> T | Unset:
    return UNSET if v is None else v


def _json(kwargs: dict[str, Any], status: int, parse: Callable[[Any], T]) -> Call[T]:
    return Call(kwargs, status, parse)


def _empty(kwargs: dict[str, Any]) -> Call[None]:
    return Call(kwargs, None, lambda _: None)


def _list(parse: Callable[[Any], T]) -> Callable[[Any], list[T]]:
    def parse_list(data: Any) -> list[T]:
        if not isinstance(data, list):
            raise TypeError("not a list")
        return [parse(x) for x in data]

    return parse_list


def _items(parse: Callable[[Any], Any]) -> Callable[[Any], Any]:
    def parse_items(data: Any) -> Any:
        return parse(data).items

    return parse_items


def _key(key: str) -> dict[str, str]:
    return {"idempotency_key": key}


# Sandboxes and command sessions.


def list_sandboxes(
    workspace: str | None, agent: str | None, label: Sequence[str] | None, usage: bool | None, helpers: bool | None
) -> Call[list[Sandbox]]:
    kw = _list_sandboxes._get_kwargs(
        workspace=_u(workspace),
        agent=_u(agent),
        label=UNSET if label is None else list(label),
        usage=_u(usage),
        helpers=_u(helpers),
    )
    return _json(kw, 200, _list(Sandbox.from_dict))


def get_sandbox(id: str) -> Call[Sandbox]:
    return _json(_get_sandbox._get_kwargs(id), 200, Sandbox.from_dict)


def create_sandbox(req: SandboxCreate | Mapping[str, Any], key: str) -> Call[Operation]:
    kw = _create_sandbox._get_kwargs(body=model(SandboxCreate, req), **_key(key))
    return _json(kw, 202, Operation.from_dict)


def start_sandbox(id: str, start_agent: bool | None, key: str) -> Call[Operation]:
    return _json(_start_sandbox._get_kwargs(id, start_agent=_u(start_agent), **_key(key)), 202, Operation.from_dict)


def stop_sandbox(id: str, timeout: int | None, key: str) -> Call[Operation]:
    return _json(_stop_sandbox._get_kwargs(id, timeout=_u(timeout), **_key(key)), 202, Operation.from_dict)


def restart_sandbox(id: str, timeout: int | None, key: str) -> Call[Operation]:
    return _json(_restart_sandbox._get_kwargs(id, timeout=_u(timeout), **_key(key)), 202, Operation.from_dict)


def update_sandbox(id: str, req: SandboxUpdate | Mapping[str, Any]) -> Call[Sandbox]:
    return _json(_update_sandbox._get_kwargs(id, body=model(SandboxUpdate, req)), 200, Sandbox.from_dict)


def sandbox_logs(id: str, source: str | None, tail: int | None, follow: bool) -> dict[str, Any]:
    """Return the arguments of the stream request of sandbox_logs."""
    kw = _get_sandbox_logs._get_kwargs(
        id,
        source=UNSET if source is None else SandboxLogSource(source),
        tail=_u(tail),
        follow=follow or UNSET,
    )
    kw["headers"] = {**kw.get("headers", {}), "Accept": "application/x-ndjson"}
    return kw


def remove_sandbox(id: str, force: bool, worktree: bool) -> Call[Operation]:
    kw = _delete_sandbox._get_kwargs(id, force=force, worktree=True if worktree else UNSET)
    return _json(kw, 202, Operation.from_dict)


def check_sandbox_clone(id: str) -> Call[Sandbox]:
    return _json(_check_sandbox_clone._get_kwargs(id), 200, Sandbox.from_dict)


def recreate_sandbox(id: str, req: SandboxRecreate | Mapping[str, Any], key: str) -> Call[Operation]:
    kw = _recreate_sandbox._get_kwargs(id, body=model(SandboxRecreate, req), **_key(key))
    return _json(kw, 202, Operation.from_dict)


def renew_lease(id: str, lease_id: str) -> Call[None]:
    return _empty(_renew_lease._get_kwargs(id, body=BuilderLease(lease_id=lease_id)))


def release_builder(id: str, lease_id: str, keep: bool) -> Call[Operation]:
    kw = _release_builder._get_kwargs(id, body=BuilderRelease(lease_id=lease_id, keep=keep))
    return _json(kw, 202, Operation.from_dict)


def sandbox_kit(id: str) -> Call[SandboxKit]:
    return _json(_get_sandbox_kit._get_kwargs(id), 200, SandboxKit.from_dict)


def sandbox_mcp(id: str, tools: bool | None) -> Call[SandboxMcp]:
    return _json(_get_sandbox_mcp._get_kwargs(id, tools=_u(tools)), 200, SandboxMcp.from_dict)


def sandbox_ssh(id: str) -> Call[SSHEndpoint]:
    return _json(_get_sandbox_ssh._get_kwargs(id), 200, SSHEndpoint.from_dict)


def sandbox_display(id: str) -> Call[SandboxDisplay]:
    return _json(_get_sandbox_display._get_kwargs(id), 200, SandboxDisplay.from_dict)


def export_manifest(id: str) -> Call[SandboxBundleManifest]:
    return _json(_get_sandbox_export_manifest._get_kwargs(id), 200, SandboxBundleManifest.from_dict)


def export_sandbox(id: str, template: bool | None, disk: str | None) -> dict[str, Any]:
    """Return the arguments of the stream request of export_sandbox."""
    return _export_sandbox._get_kwargs(
        id, template=_u(template), disk=UNSET if disk is None else ExportSandboxDisk(disk)
    )


def import_sandbox(
    name: str | None,
    workspace: str | None,
    backend: str | None,
    drop_mounts: bool,
    start: bool,
    allow_sensitive_folders: bool,
) -> dict[str, Any]:
    """Return the arguments of import_sandbox, with no body.

    The call sends no Idempotency-Key and does not send the bundle again,
    because the client cannot read a stream two times.
    """
    kw = _import_sandbox._get_kwargs(
        body=File(payload=io.BytesIO()),
        name=name or UNSET,
        workspace=workspace or UNSET,
        backend=backend or UNSET,
        drop_mounts=drop_mounts or UNSET,
        start=start or UNSET,
        allow_sensitive_folders=allow_sensitive_folders or UNSET,
    )
    kw.pop("content", None)
    return kw


def check_import(req: SandboxImportCheck | Mapping[str, Any], key: str) -> Call[SandboxImportPlan]:
    kw = _check_sandbox_import._get_kwargs(body=model(SandboxImportCheck, req), **_key(key))
    return _json(kw, 200, SandboxImportPlan.from_dict)


def create_exec(sandbox: str, req: ExecCreate | Mapping[str, Any], key: str) -> Call[Exec]:
    kw = _create_exec._get_kwargs(sandbox, body=model(ExecCreate, req), **_key(key))
    return _json(kw, 201, Exec.from_dict)


def get_exec(id: str) -> Call[Exec]:
    return _json(_get_exec._get_kwargs(id), 200, Exec.from_dict)


def list_ports(sandbox: str) -> Call[list[Port]]:
    return _json(_list_ports._get_kwargs(sandbox), 200, _list(Port.from_dict))


def publish_port(sandbox: str, port: Port | Mapping[str, Any]) -> Call[Port]:
    return _json(_publish_port._get_kwargs(sandbox, body=model(Port, port)), 201, Port.from_dict)


def unpublish_port(sandbox: str, host_port: int, host_ip: str | None) -> Call[None]:
    return _empty(_unpublish_port._get_kwargs(sandbox, host_port=host_port, host_ip=_u(host_ip)))


def sandbox_diff(sandbox: str, paths: Sequence[str] | None, stat: bool, git: bool, ignored: bool) -> Call[ReviewDiff]:
    kw = _get_sandbox_diff._get_kwargs(
        sandbox,
        path=list(paths) if paths else UNSET,
        stat=stat or UNSET,
        git=git or UNSET,
        ignored=ignored or UNSET,
    )
    return _json(kw, 200, ReviewDiff.from_dict)


def sandbox_patch(
    sandbox: str,
    paths: Sequence[str] | None,
    context: int | None,
    expect: Sequence[ReviewExpect | Mapping[str, Any]] | None,
    binary: bool,
    ignored: bool,
) -> dict[str, Any]:
    """Return the arguments of the stream request of sandbox_patch.

    With expect items, the request uses POST. Else it uses GET.
    """
    if expect:
        body = ReviewPatch(expect=[model(ReviewExpect, e) for e in expect])
        if paths:
            body.paths = list(paths)
        if context is not None:
            body.context = context
        else:
            body.context = UNSET
        if binary:
            body.binary = True
        if ignored:
            body.ignored = True
        return _post_sandbox_patch._get_kwargs(sandbox, body=body)
    return _get_sandbox_patch._get_kwargs(
        sandbox,
        path=list(paths) if paths else UNSET,
        context=_u(context),
        binary=binary or UNSET,
        git=UNSET,
        ignored=ignored or UNSET,
    )


def apply_sandbox_changes(sandbox: str, req: ReviewApply | Mapping[str, Any], key: str) -> Call[ReviewApplyResult]:
    kw = _apply_sandbox_changes._get_kwargs(sandbox, body=model(ReviewApply, req), **_key(key))
    return _json(kw, 200, ReviewApplyResult.from_dict)


def list_checkpoints(sandbox: str) -> Call[list[Checkpoint]]:
    return _json(_list_checkpoints._get_kwargs(sandbox), 200, _items(CheckpointList.from_dict))


def get_checkpoint(sandbox: str, checkpoint: str) -> Call[Checkpoint]:
    return _json(_get_checkpoint._get_kwargs(sandbox, checkpoint), 200, Checkpoint.from_dict)


def create_checkpoint(sandbox: str, req: CheckpointCreate | Mapping[str, Any] | None, key: str) -> Call[Operation]:
    kw = _create_checkpoint._get_kwargs(sandbox, body=model(CheckpointCreate, req or {}), **_key(key))
    return _json(kw, 202, Operation.from_dict)


def restore_checkpoint(
    sandbox: str, checkpoint: str, req: CheckpointRestore | Mapping[str, Any] | None, key: str
) -> Call[Operation]:
    kw = _restore_checkpoint._get_kwargs(sandbox, checkpoint, body=model(CheckpointRestore, req or {}), **_key(key))
    return _json(kw, 202, Operation.from_dict)


def remove_checkpoint(sandbox: str, checkpoint: str) -> Call[Checkpoint]:
    return _json(_delete_checkpoint._get_kwargs(sandbox, checkpoint), 200, Checkpoint.from_dict)


def diff_checkpoint(
    sandbox: str, checkpoint: str, to: str | None, parts: Sequence[CheckpointPart | str] | None, patch: bool
) -> Call[CheckpointDiff]:
    kw = _diff_checkpoint._get_kwargs(
        sandbox,
        checkpoint,
        to=to or UNSET,
        parts=[CheckpointPart(p) for p in parts] if parts else UNSET,
        patch=patch or UNSET,
    )
    return _json(kw, 200, CheckpointDiff.from_dict)


def fork_sandbox(sandbox: str, req: SandboxFork | Mapping[str, Any] | None, key: str) -> Call[Operation]:
    kw = _fork_sandbox._get_kwargs(sandbox, body=model(SandboxFork, req or {}), **_key(key))
    return _json(kw, 202, Operation.from_dict)


# Tasks and branches.


def create_branch(sandbox: str, req: SandboxBranchCreate | Mapping[str, Any] | None, key: str) -> Call[Operation]:
    kw = _create_sandbox_branch._get_kwargs(sandbox, body=model(SandboxBranchCreate, req or {}), **_key(key))
    return _json(kw, 202, Operation.from_dict)


def list_tasks() -> Call[list[Task]]:
    return _json(_list_tasks._get_kwargs(), 200, _items(TaskList.from_dict))


def get_task(task: str) -> Call[Task]:
    return _json(_get_task._get_kwargs(task), 200, Task.from_dict)


def create_task(req: TaskCreate | Mapping[str, Any], key: str) -> Call[Task]:
    return _json(_create_task._get_kwargs(body=model(TaskCreate, req), **_key(key)), 201, Task.from_dict)


def stop_task(task: str, attempt: int | None, key: str) -> Call[Task]:
    return _json(_stop_task._get_kwargs(task, attempt=_u(attempt), **_key(key)), 200, Task.from_dict)


def remove_task(task: str, force: bool) -> Call[None]:
    return _empty(_delete_task._get_kwargs(task, force=force or UNSET))


def pick_task_attempt(
    task: str, attempt: int, req: TaskPick | Mapping[str, Any] | None, key: str
) -> Call[SandboxBranch]:
    kw = _pick_task_attempt._get_kwargs(task, attempt, body=model(TaskPick, req or {}), **_key(key))
    return _json(kw, 200, SandboxBranch.from_dict)


def task_log(task: str, attempt: int, check: bool, offset: int) -> dict[str, Any]:
    """Return the arguments of the stream request of task_log."""
    return _get_task_log._get_kwargs(task, attempt, check=check or UNSET, offset=offset or UNSET)


def task_diff(task: str, attempt: int, to: int | None) -> dict[str, Any]:
    """Return the arguments of the stream request of task_diff."""
    return _get_task_diff._get_kwargs(task, attempt, to=_u(to))


# Long operations.


def get_operation(id: str, wait: int | None = None, revision: int | None = None) -> Call[Operation]:
    return _json(_get_operation._get_kwargs(id, wait=_u(wait), revision=_u(revision)), 200, Operation.from_dict)


def cancel_operation(id: str) -> Call[Operation]:
    return _json(_cancel_operation._get_kwargs(id), 202, Operation.from_dict)


def submit_operation_code(id: str, code: str, key: str) -> Call[Operation]:
    kw = _submit_operation_code._get_kwargs(id, body=LoginCode(code=code), **_key(key))
    return _json(kw, 200, Operation.from_dict)


# Network policy.


def get_policy() -> Call[Policy]:
    return _json(_get_policy._get_kwargs(), 200, Policy.from_dict)


def update_policy(u: PolicyUpdate | Mapping[str, Any]) -> Call[Policy]:
    return _json(_update_policy._get_kwargs(body=model(PolicyUpdate, u)), 200, Policy.from_dict)


def list_policy_rules(sandbox: str | None, include_preset: bool | None) -> Call[list[PolicyRule]]:
    kw = _list_policy_rules._get_kwargs(sandbox=_u(sandbox), include_preset=_u(include_preset))
    return _json(kw, 200, _list(PolicyRule.from_dict))


def create_policy_rule(r: PolicyRuleCreate | Mapping[str, Any], key: str) -> Call[PolicyRule]:
    kw = _create_policy_rule._get_kwargs(body=model(PolicyRuleCreate, r), **_key(key))
    return _json(kw, 201, PolicyRule.from_dict)


def policy_groups() -> Call[list[PolicyGroup]]:
    return _json(_list_policy_groups._get_kwargs(), 200, _list(PolicyGroup.from_dict))


def delete_policy_rules(id: str | None, sandbox: str | None) -> Call[None]:
    return _empty(_delete_policy_rules._get_kwargs(id=_u(id), sandbox=_u(sandbox)))


def check_policy(req: PolicyCheckRequest | Mapping[str, Any]) -> Call[PolicyCheckResult]:
    kw = _check_policy._get_kwargs(body=model(PolicyCheckRequest, req))
    return _json(kw, 200, PolicyCheckResult.from_dict)


def _check_time(name: str, t: datetime.datetime | None) -> None:
    # A time with no time zone has no meaning for the daemon.
    if t is not None and t.utcoffset() is None:
        raise ValueError(f"{name} must have a time zone, for example datetime.UTC")


def policy_log(
    sandbox: str | None,
    decision: str | None,
    since: datetime.datetime | None,
    limit: int | None,
    host: str | None = None,
    rule: str | None = None,
) -> Call[list[NetworkRecord]]:
    _check_time("since", since)
    kw = _get_policy_log._get_kwargs(
        sandbox=_u(sandbox),
        decision=UNSET if decision is None else GetPolicyLogDecision(decision),
        since=_u(since),
        limit=_u(limit),
        host=_u(host),
        rule=_u(rule),
    )
    return _json(kw, 200, _list(NetworkRecord.from_dict))


def policy_connections(sandbox: str | None) -> Call[list[NetworkConnection]]:
    kw = _list_policy_connections._get_kwargs(sandbox=_u(sandbox))
    return _json(kw, 200, _list(NetworkConnection.from_dict))


def policy_log_ocsf(
    sandbox: str | None,
    decision: str | None,
    since: datetime.datetime | None,
    until: datetime.datetime | None,
    limit: int | None,
    host: str | None = None,
    rule: str | None = None,
) -> dict[str, Any]:
    """Return the arguments of the stream request of policy_log_ocsf."""
    _check_time("since", since)
    _check_time("until", until)
    kw = _get_policy_log_ocsf._get_kwargs(
        sandbox=_u(sandbox),
        decision=UNSET if decision is None else GetPolicyLogOcsfDecision(decision),
        since=_u(since),
        until=_u(until),
        limit=_u(limit),
        host=_u(host),
        rule=_u(rule),
    )
    kw["headers"] = {**kw.get("headers", {}), "Accept": "application/x-ndjson"}
    return kw


# Secrets and credential services. No call returns a secret value, and the
# value is never in an error.


def list_secrets() -> Call[list[Secret]]:
    return _json(_list_secrets._get_kwargs(), 200, _list(Secret.from_dict))


def put_secret(scope: str, name: str, value: str, spec: CustomSecretSpec | Mapping[str, Any] | None) -> Call[Secret]:
    body = SecretValue(value=value)
    if spec is not None:
        body.custom = model(CustomSecretSpec, spec)
    return _json(_put_secret._get_kwargs(scope, name, body=body), 200, Secret.from_dict)


def redefine_custom_secret(scope: str, name: str, spec: CustomSecretSpec | Mapping[str, Any]) -> Call[Secret]:
    body = SecretValue(value="", keep_value=True, custom=model(CustomSecretSpec, spec))
    return _json(_put_secret._get_kwargs(scope, name, body=body), 200, Secret.from_dict)


def verify_secret(scope: str, name: str) -> Call[SecretVerification]:
    return _json(_verify_secret._get_kwargs(scope, name), 200, SecretVerification.from_dict)


def delete_secret(scope: str, name: str) -> Call[None]:
    return _empty(_delete_secret._get_kwargs(scope, name))


def start_secret_login(scope: str, name: str, req: SecretLoginRequest | Mapping[str, Any], key: str) -> Call[Operation]:
    kw = _start_secret_login._get_kwargs(scope, name, body=model(SecretLoginRequest, req), **_key(key))
    return _json(kw, 202, Operation.from_dict)


def set_secret_helper(scope: str, name: str, ref: SecretHelperRef | Mapping[str, Any], key: str) -> Call[Secret]:
    kw = _put_secret_helper._get_kwargs(scope, name, body=model(SecretHelperRef, ref), **_key(key))
    return _json(kw, 200, Secret.from_dict)


def secret_helpers() -> Call[list[SecretHelper]]:
    return _json(_list_secret_helpers._get_kwargs(), 200, _items(SecretHelperList.from_dict))


def secret_helper_keys(name: str) -> Call[list[SecretHelperKey]]:
    return _json(_list_secret_helper_keys._get_kwargs(name), 200, _items(SecretHelperKeyList.from_dict))


def list_services() -> Call[list[Service]]:
    return _json(_list_services._get_kwargs(), 200, _list(Service.from_dict))


# Approvals.


def list_approvals() -> Call[list[Approval]]:
    return _json(_list_approvals._get_kwargs(), 200, _list(Approval.from_dict))


def answer_approval(id: str, a: ApprovalAnswer | Mapping[str, Any]) -> Call[Approval]:
    return _json(_answer_approval._get_kwargs(id, body=model(ApprovalAnswer, a)), 200, Approval.from_dict)


# Templates.


def list_templates() -> Call[list[Template]]:
    return _json(_list_templates._get_kwargs(), 200, _list(Template.from_dict))


def pull_template(ref: str, key: str) -> Call[Operation]:
    return _json(_pull_template._get_kwargs(body=TemplatePull(ref=ref), **_key(key)), 202, Operation.from_dict)


def import_template(format: str, tag: str | None) -> dict[str, Any]:
    """Return the arguments of import_template, with no body.

    format is "docker-archive" or "oci-layout". The call sends no
    Idempotency-Key.
    """
    if format not in ("docker-archive", "oci-layout"):
        from .text import go_quote

        raise ValueError(f"the template import format must be docker-archive or oci-layout, not {go_quote(format)}")
    kw = _import_template._get_kwargs(
        body=File(payload=io.BytesIO()), format_=ImportTemplateFormat(format), tag=tag or UNSET
    )
    kw.pop("content", None)
    return kw


def save_template(req: TemplateSave | Mapping[str, Any], key: str) -> Call[Operation]:
    kw = _save_template._get_kwargs(body=model(TemplateSave, req), **_key(key))
    return _json(kw, 202, Operation.from_dict)


def export_template(id: str) -> dict[str, Any]:
    """Return the arguments of the stream request of export_template."""
    return _export_template._get_kwargs(id)


def push_template(template: str, destination: str, key: str) -> Call[Operation]:
    kw = _push_template._get_kwargs(body=TemplatePush(template=template, destination=destination), **_key(key))
    return _json(kw, 202, Operation.from_dict)


def delete_template(id: str) -> Call[None]:
    return _empty(_delete_template._get_kwargs(id))


def prune_templates(all: bool, dry_run: bool) -> Call[TemplatePruneResult]:
    kw = _prune_templates._get_kwargs(body=TemplatePrune(all_=all, dry_run=dry_run))
    return _json(kw, 200, TemplatePruneResult.from_dict)


# The daemon.


def system_info() -> Call[SystemInfo]:
    return _json(_get_system_info._get_kwargs(), 200, SystemInfo.from_dict)


def health() -> Call[Health]:
    return _json(_get_health._get_kwargs(), 200, Health.from_dict)


def daemon_profile(kind: str, seconds: int | None) -> dict[str, Any]:
    """Return the arguments of the stream request of daemon_profile."""
    return _get_daemon_profile._get_kwargs(kind=GetDaemonProfileKind(kind), seconds=_u(seconds))


def disk_usage() -> Call[DiskUsage]:
    return _json(_get_disk_usage._get_kwargs(), 200, DiskUsage.from_dict)


def clear_mirror() -> Call[int]:
    def parse(data: Any) -> int:
        return MirrorClear.from_dict(data).freed_bytes

    return _json(_clear_mirror._get_kwargs(), 200, parse)


def clear_build_cache() -> Call[BuildCacheClear]:
    return _json(_clear_build_cache._get_kwargs(), 200, BuildCacheClear.from_dict)


def daemon_settings() -> Call[DaemonSettings]:
    return _json(_get_daemon_settings._get_kwargs(), 200, DaemonSettings.from_dict)


def update_daemon_settings(u: DaemonSettingsUpdate | Mapping[str, Any]) -> Call[DaemonSettings]:
    kw = _update_daemon_settings._get_kwargs(body=model(DaemonSettingsUpdate, u))
    return _json(kw, 200, DaemonSettings.from_dict)


def settings() -> Call[SettingsList]:
    return _json(_list_settings._get_kwargs(), 200, SettingsList.from_dict)


def change_settings(c: SettingsChange | Mapping[str, Any]) -> Call[SettingsChangeResult]:
    kw = _change_settings._get_kwargs(body=model(SettingsChange, c))
    return _json(kw, 200, SettingsChangeResult.from_dict)


def set_log_level(level: str) -> Call[LogLevelSettings]:
    kw = _set_log_level._get_kwargs(body=model(LogLevelSettings, {"level": str(level)}))
    return _json(kw, 200, LogLevelSettings.from_dict)


def reload_daemon(key: str) -> Call[ReloadResult]:
    return _json(_reload_daemon._get_kwargs(**_key(key)), 200, ReloadResult.from_dict)


def shutdown_daemon(key: str) -> Call[ShutdownResult]:
    return _json(_shutdown_daemon._get_kwargs(**_key(key)), 202, ShutdownResult.from_dict)


def remote_access() -> Call[RemoteAccess]:
    return _json(_get_remote_access._get_kwargs(), 200, RemoteAccess.from_dict)


def create_tls_client(req: TLSClientCreate | Mapping[str, Any]) -> Call[TLSClientBundle]:
    kw = _create_tls_client._get_kwargs(body=model(TLSClientCreate, req))
    return _json(kw, 201, TLSClientBundle.from_dict)


def event_sinks() -> Call[list[EventSink]]:
    return _json(_list_event_sinks._get_kwargs(), 200, _items(EventSinkList.from_dict))


def put_event_sink_credential(name: str, cred: EventSinkCredential | Mapping[str, Any], key: str) -> Call[None]:
    return _empty(_put_event_sink_credential._get_kwargs(name, body=model(EventSinkCredential, cred), **_key(key)))


def driver_plugins() -> Call[list[DriverPlugin]]:
    return _json(_list_driver_plugins._get_kwargs(), 200, _items(DriverPluginList.from_dict))


# Skills.


def list_skills() -> Call[list[Skill]]:
    return _json(_list_skills._get_kwargs(), 200, _items(SkillList.from_dict))


def add_skill(
    source: str,
    name: str | None,
    commit: str | None,
    ref: str | None,
    path: str | None,
    scope: str | None,
    workspace: str | None,
    agents: Iterable[str] | None,
    replace: bool,
) -> dict[str, Any]:
    """Return the arguments of add_skill, with no body."""
    kw = _add_skill._get_kwargs(
        body=File(payload=io.BytesIO()),
        source=source,
        name=name or UNSET,
        commit=commit or UNSET,
        ref=ref or UNSET,
        path=path or UNSET,
        scope=SkillScope(scope) if scope else UNSET,
        workspace=workspace or UNSET,
        agents=",".join(agents) if agents else UNSET,
        replace=replace or UNSET,
    )
    kw.pop("content", None)
    return kw


def remove_skill(name: str, scope: str | None, workspace: str | None) -> Call[None]:
    kw = _delete_skill._get_kwargs(name, scope=SkillScope(scope) if scope else UNSET, workspace=workspace or UNSET)
    return _empty(kw)


# Agents.


def list_agents(check: bool) -> Call[list[AgentInfo]]:
    return _json(_list_agents._get_kwargs(check=check or UNSET), 200, _list(AgentInfo.from_dict))


def update_agent(name: str, version: str | None, key: str) -> Call[Operation]:
    body = AgentUpdate(version=_u(version))
    return _json(_update_agent._get_kwargs(name, body=body, **_key(key)), 202, Operation.from_dict)


def agent(name: str) -> Call[AgentInfo]:
    return _json(_get_agent._get_kwargs(name), 200, AgentInfo.from_dict)


def add_agent(req: AgentAdd | Mapping[str, Any], key: str) -> Call[AgentInfo]:
    kw = _add_agent._get_kwargs(body=model(AgentAdd, req), **_key(key))
    return _json(kw, 201, AgentInfo.from_dict)


def remove_agent(name: str) -> Call[None]:
    return _empty(_remove_agent._get_kwargs(name))


def check_model(req: ModelCheck | Mapping[str, Any]) -> Call[ModelCheckResult]:
    return _json(_check_model._get_kwargs(body=model(ModelCheck, req)), 200, ModelCheckResult.from_dict)


# Kits.


def list_kits() -> Call[list[Kit]]:
    return _json(_list_kits._get_kwargs(), 200, _items(KitList.from_dict))


def pull_kit(ref: str, key: str) -> Call[Operation]:
    return _json(_pull_kit._get_kwargs(body=KitPull(ref=ref), **_key(key)), 202, Operation.from_dict)


def inspect_kit(req: KitInspectRequest | Mapping[str, Any], key: str) -> Call[KitInspection]:
    kw = _inspect_kit._get_kwargs(body=model(KitInspectRequest, req), **_key(key))
    return _json(kw, 200, KitInspection.from_dict)


def remove_kit(id: str) -> Call[None]:
    return _empty(_remove_kit._get_kwargs(id))


def list_kit_grants() -> Call[list[KitGrant]]:
    return _json(_list_kit_grants._get_kwargs(), 200, _items(KitGrantList.from_dict))


def put_kit_grant(req: KitGrantRequest | Mapping[str, Any], key: str) -> Call[KitGrant]:
    kw = _put_kit_grant._get_kwargs(body=model(KitGrantRequest, req), **_key(key))
    return _json(kw, 200, KitGrant.from_dict)


def delete_kit_grant(id: str) -> Call[None]:
    return _empty(_delete_kit_grant._get_kwargs(id))


def list_host_mounts(ref: str | None) -> Call[list[HostMount]]:
    return _json(_list_host_mounts._get_kwargs(ref=_u(ref)), 200, _items(HostMountList.from_dict))


def remove_host_mount(id: str) -> Call[None]:
    return _empty(_remove_host_mount._get_kwargs(id))


def list_volumes(sandbox: str | None, name: str | None) -> Call[list[Volume]]:
    kw = _list_volumes._get_kwargs(sandbox=_u(sandbox), name=_u(name))
    return _json(kw, 200, _items(VolumeList.from_dict))


def remove_volume(name: str, sandbox: str | None) -> Call[None]:
    return _empty(_remove_volume._get_kwargs(name, sandbox=_u(sandbox)))


def list_package_caches() -> Call[list[PackageCache]]:
    return _json(_list_package_caches._get_kwargs(), 200, _items(PackageCacheList.from_dict))


def remove_package_cache(id: str) -> Call[None]:
    return _empty(_remove_package_cache._get_kwargs(id))


# The conversations of the agents that the daemon keeps.


def list_history(workspace: str | None, agent: str | None, sandbox: str | None) -> Call[list[HistoryEntry]]:
    kw = _list_history._get_kwargs(workspace=_u(workspace), agent=_u(agent), sandbox=_u(sandbox))
    return _json(kw, 200, _items(HistoryList.from_dict))


def remove_history(id: str) -> Call[None]:
    return _empty(_remove_history._get_kwargs(id))


def history_transcript(id: str) -> dict[str, Any]:
    return _get_history_transcript._get_kwargs(id)


def history_files(id: str) -> dict[str, Any]:
    return _get_history_files._get_kwargs(id)


def restore_history(id: str, sandbox: str) -> Call[None]:
    return _empty(_restore_history._get_kwargs(id, body=HistoryRestore(sandbox=sandbox)))


# The tokens and the cost of the agents.


def usage(since: datetime.datetime | None, by: str | None, sandbox: str | None) -> Call[UsageReport]:
    _check_time("since", since)
    kw = _get_usage._get_kwargs(since=_u(since), by=UNSET if by is None else UsageGroup(by), sandbox=_u(sandbox))
    return _json(kw, 200, UsageReport.from_dict)


def sandbox_budget(id: str) -> Call[BudgetStatus]:
    return _json(_get_sandbox_budget._get_kwargs(id), 200, BudgetStatus.from_dict)


def put_sandbox_budget(id: str, budget: Budget | Mapping[str, Any]) -> Call[BudgetStatus]:
    return _json(_put_sandbox_budget._get_kwargs(id, body=model(Budget, budget)), 200, BudgetStatus.from_dict)


def delete_sandbox_budget(id: str) -> Call[BudgetStatus]:
    return _json(_delete_sandbox_budget._get_kwargs(id), 200, BudgetStatus.from_dict)


def check_sandbox_guards(id: str) -> Call[list[GuardAlert]]:
    return _json(_check_sandbox_guards._get_kwargs(id), 200, _list(GuardAlert.from_dict))


def list_guard_alerts(sandbox: str | None, closed: bool | None) -> Call[list[GuardAlert]]:
    kw = _list_guard_alerts._get_kwargs(sandbox=_u(sandbox), closed=_u(closed))
    return _json(kw, 200, _list(GuardAlert.from_dict))


def guard_alert(id: str) -> Call[GuardChange]:
    return _json(_get_guard_alert._get_kwargs(id), 200, GuardChange.from_dict)


def restore_guard_alert(id: str) -> Call[GuardAlert]:
    return _json(_restore_guard_alert._get_kwargs(id), 200, GuardAlert.from_dict)


def accept_guard_alert(id: str) -> Call[GuardAlert]:
    return _json(_accept_guard_alert._get_kwargs(id), 200, GuardAlert.from_dict)


def delete_guard_alert(id: str) -> Call[None]:
    return _empty(_delete_guard_alert._get_kwargs(id))


# API tokens.


def list_tokens() -> Call[list[Token]]:
    return _json(_list_tokens._get_kwargs(), 200, _items(TokenList.from_dict))


def create_token(req: TokenCreate | Mapping[str, Any]) -> Call[TokenCreated]:
    return _json(_create_token._get_kwargs(body=model(TokenCreate, req)), 201, TokenCreated.from_dict)


def delete_token(id: str) -> Call[None]:
    return _empty(_delete_token._get_kwargs(id))


# MCP servers.


def list_mcp_servers(scope: str | None, sandbox: str | None) -> Call[list[McpServer]]:
    kw = _list_mcp_servers._get_kwargs(scope=_u(scope), sandbox=_u(sandbox))
    return _json(kw, 200, _items(McpServerList.from_dict))


def mcp_server(scope: str, name: str) -> Call[McpServer]:
    return _json(_get_mcp_server._get_kwargs(scope, name), 200, McpServer.from_dict)


def put_mcp_server(scope: str, name: str, spec: McpServerSpec | Mapping[str, Any], key: str) -> Call[McpServer]:
    kw = _put_mcp_server._get_kwargs(scope, name, body=model(McpServerSpec, spec), **_key(key))
    return _json(kw, 200, McpServer.from_dict)


def delete_mcp_server(scope: str, name: str) -> Call[None]:
    return _empty(_delete_mcp_server._get_kwargs(scope, name))


def approve_mcp_server(scope: str, name: str, key: str) -> Call[McpServer]:
    return _json(_approve_mcp_server._get_kwargs(scope, name, **_key(key)), 200, McpServer.from_dict)


def start_mcp_login(scope: str, name: str, req: McpLoginRequest | Mapping[str, Any], key: str) -> Call[Operation]:
    kw = _start_mcp_login._get_kwargs(scope, name, body=model(McpLoginRequest, req), **_key(key))
    return _json(kw, 202, Operation.from_dict)


def delete_mcp_login(scope: str, name: str) -> Call[None]:
    return _empty(_delete_mcp_login._get_kwargs(scope, name))


# The organisation policy.


def org_policy() -> Call[OrgPolicy]:
    return _json(_get_org_policy._get_kwargs(), 200, OrgPolicy.from_dict)


def reload_org_policy(key: str) -> Call[OrgPolicy]:
    return _json(_reload_org_policy._get_kwargs(**_key(key)), 200, OrgPolicy.from_dict)
