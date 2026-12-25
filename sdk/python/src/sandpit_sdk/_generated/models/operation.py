from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.operation_kind import OperationKind
from ..models.operation_state import OperationState
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.checkpoint import Checkpoint
    from ..models.download import Download
    from ..models.error import Error
    from ..models.sandbox import Sandbox
    from ..models.sandbox_branch import SandboxBranch
    from ..models.secret_login import SecretLogin
    from ..models.template import Template


T = TypeVar("T", bound="Operation")


@_attrs_define
class Operation:
    """
    Attributes:
        id (str):
        kind (OperationKind):
        state (OperationState):
        created_at (datetime.datetime):
        target (str | Unset): Sandbox ID, template reference or kit reference. For a
            `template.pull` of an agent, it can be the name of the agent. For
            `secret.login`, the secret as `<scope>/<name>`. For `mcp.login`,
            the MCP server as `<scope>/<name>`. For `agent.update`, the
            name of the agent. For `sandbox.fork`, the name of the new
            sandbox.
        progress (str | Unset):
        revision (int | Unset): A number that grows with each change of the state, the progress
            text or the login. Give it to `getOperation` to wait for the next
            change. The operation events do not have it.
        warnings (list[str] | Unset): What is special in the result, for example the reason for
            another base image. The warnings of a new sandbox are in
            `sandbox.warnings`.
        error (Error | Unset):
        sandbox (Sandbox | Unset):
        template (Template | Unset):
        login (SecretLogin | Unset): An OAuth login on the host. No field has a token.
        checkpoint (Checkpoint | Unset): A copy of the state of a sandbox. A part that the checkpoint does not have is
            not set.
        branch (SandboxBranch | Unset):
        download (Download | Unset): The download of the layers of a template image. An operation has it
            only while it downloads layers. The layers that the host has already
            do not count. The `operation` events never have it: poll the
            operation.
        reused (bool | Unset): Only for `sandbox.create`. `true`: the sandbox existed before the
            request, and the operation made no new one. `false`: the
            operation makes the sandbox. A daemon of an older version does
            not send it.
        finished_at (datetime.datetime | None | Unset):
    """

    id: str
    kind: OperationKind
    state: OperationState
    created_at: datetime.datetime
    target: str | Unset = UNSET
    progress: str | Unset = UNSET
    revision: int | Unset = UNSET
    warnings: list[str] | Unset = UNSET
    error: Error | Unset = UNSET
    sandbox: Sandbox | Unset = UNSET
    template: Template | Unset = UNSET
    login: SecretLogin | Unset = UNSET
    checkpoint: Checkpoint | Unset = UNSET
    branch: SandboxBranch | Unset = UNSET
    download: Download | Unset = UNSET
    reused: bool | Unset = UNSET
    finished_at: datetime.datetime | None | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        id = self.id

        kind = self.kind.value

        state = self.state.value

        created_at = self.created_at.isoformat()

        target = self.target

        progress = self.progress

        revision = self.revision

        warnings: list[str] | Unset = UNSET
        if not isinstance(self.warnings, Unset):
            warnings = self.warnings

        error: dict[str, Any] | Unset = UNSET
        if not isinstance(self.error, Unset):
            error = self.error.to_dict()

        sandbox: dict[str, Any] | Unset = UNSET
        if not isinstance(self.sandbox, Unset):
            sandbox = self.sandbox.to_dict()

        template: dict[str, Any] | Unset = UNSET
        if not isinstance(self.template, Unset):
            template = self.template.to_dict()

        login: dict[str, Any] | Unset = UNSET
        if not isinstance(self.login, Unset):
            login = self.login.to_dict()

        checkpoint: dict[str, Any] | Unset = UNSET
        if not isinstance(self.checkpoint, Unset):
            checkpoint = self.checkpoint.to_dict()

        branch: dict[str, Any] | Unset = UNSET
        if not isinstance(self.branch, Unset):
            branch = self.branch.to_dict()

        download: dict[str, Any] | Unset = UNSET
        if not isinstance(self.download, Unset):
            download = self.download.to_dict()

        reused = self.reused

        finished_at: None | str | Unset
        if isinstance(self.finished_at, Unset):
            finished_at = UNSET
        elif isinstance(self.finished_at, datetime.datetime):
            finished_at = self.finished_at.isoformat()
        else:
            finished_at = self.finished_at

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "id": id,
                "kind": kind,
                "state": state,
                "created_at": created_at,
            }
        )
        if target is not UNSET:
            field_dict["target"] = target
        if progress is not UNSET:
            field_dict["progress"] = progress
        if revision is not UNSET:
            field_dict["revision"] = revision
        if warnings is not UNSET:
            field_dict["warnings"] = warnings
        if error is not UNSET:
            field_dict["error"] = error
        if sandbox is not UNSET:
            field_dict["sandbox"] = sandbox
        if template is not UNSET:
            field_dict["template"] = template
        if login is not UNSET:
            field_dict["login"] = login
        if checkpoint is not UNSET:
            field_dict["checkpoint"] = checkpoint
        if branch is not UNSET:
            field_dict["branch"] = branch
        if download is not UNSET:
            field_dict["download"] = download
        if reused is not UNSET:
            field_dict["reused"] = reused
        if finished_at is not UNSET:
            field_dict["finished_at"] = finished_at

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.checkpoint import Checkpoint  # noqa: PLC0415
        from ..models.download import Download  # noqa: PLC0415
        from ..models.error import Error  # noqa: PLC0415
        from ..models.sandbox import Sandbox  # noqa: PLC0415
        from ..models.sandbox_branch import SandboxBranch  # noqa: PLC0415
        from ..models.secret_login import SecretLogin  # noqa: PLC0415
        from ..models.template import Template  # noqa: PLC0415

        d = dict(src_dict)
        id = d.pop("id")

        kind = OperationKind(d.pop("kind"))

        state = OperationState(d.pop("state"))

        created_at = datetime.datetime.fromisoformat(d.pop("created_at"))

        target = d.pop("target", UNSET)

        progress = d.pop("progress", UNSET)

        revision = d.pop("revision", UNSET)

        warnings = cast(list[str], d.pop("warnings", UNSET))

        _error = d.pop("error", UNSET)
        error: Error | Unset
        if isinstance(_error, Unset):
            error = UNSET
        else:
            error = Error.from_dict(_error)

        _sandbox = d.pop("sandbox", UNSET)
        sandbox: Sandbox | Unset
        if isinstance(_sandbox, Unset):
            sandbox = UNSET
        else:
            sandbox = Sandbox.from_dict(_sandbox)

        _template = d.pop("template", UNSET)
        template: Template | Unset
        if isinstance(_template, Unset):
            template = UNSET
        else:
            template = Template.from_dict(_template)

        _login = d.pop("login", UNSET)
        login: SecretLogin | Unset
        if isinstance(_login, Unset):
            login = UNSET
        else:
            login = SecretLogin.from_dict(_login)

        _checkpoint = d.pop("checkpoint", UNSET)
        checkpoint: Checkpoint | Unset
        if isinstance(_checkpoint, Unset):
            checkpoint = UNSET
        else:
            checkpoint = Checkpoint.from_dict(_checkpoint)

        _branch = d.pop("branch", UNSET)
        branch: SandboxBranch | Unset
        if isinstance(_branch, Unset):
            branch = UNSET
        else:
            branch = SandboxBranch.from_dict(_branch)

        _download = d.pop("download", UNSET)
        download: Download | Unset
        if isinstance(_download, Unset):
            download = UNSET
        else:
            download = Download.from_dict(_download)

        reused = d.pop("reused", UNSET)

        def _parse_finished_at(data: object) -> datetime.datetime | None | Unset:
            if data is None:
                return data
            if isinstance(data, Unset):
                return data
            try:
                if not isinstance(data, str):
                    raise TypeError()
                finished_at_type_0 = datetime.datetime.fromisoformat(data)

                return finished_at_type_0
            except (TypeError, ValueError, AttributeError, KeyError):
                pass
            return cast(datetime.datetime | None | Unset, data)

        finished_at = _parse_finished_at(d.pop("finished_at", UNSET))

        operation = cls(
            id=id,
            kind=kind,
            state=state,
            created_at=created_at,
            target=target,
            progress=progress,
            revision=revision,
            warnings=warnings,
            error=error,
            sandbox=sandbox,
            template=template,
            login=login,
            checkpoint=checkpoint,
            branch=branch,
            download=download,
            reused=reused,
            finished_at=finished_at,
        )

        operation.additional_properties = d
        return operation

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
