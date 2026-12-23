from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.workspace_mode import WorkspaceMode
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.import_problem import ImportProblem


T = TypeVar("T", bound="SandboxImportPlan")


@_attrs_define
class SandboxImportPlan:
    """
    Attributes:
        ok (bool): True when the import can run.
        name (str):
        backend (str):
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
        problems (list[ImportProblem]):
        disk_format (str | Unset): The disk form that the import needs: `rootfs-layer` or `disk-image`.
        needs_template (bool | Unset): True when this host does not have the template, so the bundle must have it.
        warnings (list[str] | Unset): Things that do not move, for example volumes, host mounts and the MCP servers of
            the sandbox.
    """

    ok: bool
    name: str
    backend: str
    mode: WorkspaceMode
    problems: list[ImportProblem]
    disk_format: str | Unset = UNSET
    needs_template: bool | Unset = UNSET
    warnings: list[str] | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        ok = self.ok

        name = self.name

        backend = self.backend

        mode = self.mode.value

        problems = []
        for problems_item_data in self.problems:
            problems_item = problems_item_data.to_dict()
            problems.append(problems_item)

        disk_format = self.disk_format

        needs_template = self.needs_template

        warnings: list[str] | Unset = UNSET
        if not isinstance(self.warnings, Unset):
            warnings = self.warnings

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "ok": ok,
                "name": name,
                "backend": backend,
                "mode": mode,
                "problems": problems,
            }
        )
        if disk_format is not UNSET:
            field_dict["disk_format"] = disk_format
        if needs_template is not UNSET:
            field_dict["needs_template"] = needs_template
        if warnings is not UNSET:
            field_dict["warnings"] = warnings

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.import_problem import ImportProblem  # noqa: PLC0415

        d = dict(src_dict)
        ok = d.pop("ok")

        name = d.pop("name")

        backend = d.pop("backend")

        mode = WorkspaceMode(d.pop("mode"))

        problems = []
        _problems = d.pop("problems")
        for problems_item_data in _problems:
            problems_item = ImportProblem.from_dict(problems_item_data)

            problems.append(problems_item)

        disk_format = d.pop("disk_format", UNSET)

        needs_template = d.pop("needs_template", UNSET)

        warnings = cast(list[str], d.pop("warnings", UNSET))

        sandbox_import_plan = cls(
            ok=ok,
            name=name,
            backend=backend,
            mode=mode,
            problems=problems,
            disk_format=disk_format,
            needs_template=needs_template,
            warnings=warnings,
        )

        sandbox_import_plan.additional_properties = d
        return sandbox_import_plan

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
