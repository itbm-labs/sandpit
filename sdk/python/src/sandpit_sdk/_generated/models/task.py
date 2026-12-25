from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.workspace_mode import WorkspaceMode
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.resources import Resources
    from ..models.task_attempt import TaskAttempt


T = TypeVar("T", bound="Task")


@_attrs_define
class Task:
    """
    Attributes:
        id (str):
        name (str):
        prompt (str):
        repository (str): The folder of the host repository.
        base (str): The commit that the attempts start from.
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
        active (bool): True while an attempt did not end.
        created_at (datetime.datetime):
        attempts (list[TaskAttempt]):
        folder (str | Unset): The folder of the repository where the agent and the check run. Not set for the top
            folder.
        check (str | Unset): The check command.
        parallel (int | Unset):
        timeout_s (int | Unset):
        resources (Resources | Unset):
        keep_running (bool | Unset): True when the sandboxes run on after the end of their attempts.
    """

    id: str
    name: str
    prompt: str
    repository: str
    base: str
    mode: WorkspaceMode
    active: bool
    created_at: datetime.datetime
    attempts: list[TaskAttempt]
    folder: str | Unset = UNSET
    check: str | Unset = UNSET
    parallel: int | Unset = UNSET
    timeout_s: int | Unset = UNSET
    resources: Resources | Unset = UNSET
    keep_running: bool | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        id = self.id

        name = self.name

        prompt = self.prompt

        repository = self.repository

        base = self.base

        mode = self.mode.value

        active = self.active

        created_at = self.created_at.isoformat()

        attempts = []
        for attempts_item_data in self.attempts:
            attempts_item = attempts_item_data.to_dict()
            attempts.append(attempts_item)

        folder = self.folder

        check = self.check

        parallel = self.parallel

        timeout_s = self.timeout_s

        resources: dict[str, Any] | Unset = UNSET
        if not isinstance(self.resources, Unset):
            resources = self.resources.to_dict()

        keep_running = self.keep_running

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "id": id,
                "name": name,
                "prompt": prompt,
                "repository": repository,
                "base": base,
                "mode": mode,
                "active": active,
                "created_at": created_at,
                "attempts": attempts,
            }
        )
        if folder is not UNSET:
            field_dict["folder"] = folder
        if check is not UNSET:
            field_dict["check"] = check
        if parallel is not UNSET:
            field_dict["parallel"] = parallel
        if timeout_s is not UNSET:
            field_dict["timeout_s"] = timeout_s
        if resources is not UNSET:
            field_dict["resources"] = resources
        if keep_running is not UNSET:
            field_dict["keep_running"] = keep_running

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.resources import Resources  # noqa: PLC0415
        from ..models.task_attempt import TaskAttempt  # noqa: PLC0415

        d = dict(src_dict)
        id = d.pop("id")

        name = d.pop("name")

        prompt = d.pop("prompt")

        repository = d.pop("repository")

        base = d.pop("base")

        mode = WorkspaceMode(d.pop("mode"))

        active = d.pop("active")

        created_at = datetime.datetime.fromisoformat(d.pop("created_at"))

        attempts = []
        _attempts = d.pop("attempts")
        for attempts_item_data in _attempts:
            attempts_item = TaskAttempt.from_dict(attempts_item_data)

            attempts.append(attempts_item)

        folder = d.pop("folder", UNSET)

        check = d.pop("check", UNSET)

        parallel = d.pop("parallel", UNSET)

        timeout_s = d.pop("timeout_s", UNSET)

        _resources = d.pop("resources", UNSET)
        resources: Resources | Unset
        if isinstance(_resources, Unset):
            resources = UNSET
        else:
            resources = Resources.from_dict(_resources)

        keep_running = d.pop("keep_running", UNSET)

        task = cls(
            id=id,
            name=name,
            prompt=prompt,
            repository=repository,
            base=base,
            mode=mode,
            active=active,
            created_at=created_at,
            attempts=attempts,
            folder=folder,
            check=check,
            parallel=parallel,
            timeout_s=timeout_s,
            resources=resources,
            keep_running=keep_running,
        )

        task.additional_properties = d
        return task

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
