from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.task_state import TaskState
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.task_check import TaskCheck
    from ..models.task_result import TaskResult


T = TypeVar("T", bound="TaskAttempt")


@_attrs_define
class TaskAttempt:
    """
    Attributes:
        number (int):
        agent (str):
        sandbox (str): The name of the sandbox.
        state (TaskState): The state of an attempt. `saving` gets the result, and `checking`
            runs the check command. The last three states are final.
        sandbox_id (str | Unset): The ID of the sandbox. Not set before the sandbox exists.
        exit_code (int | Unset): The exit code of the agent.
        error (str | Unset): Why the attempt failed.
        hint (str | Unset):
        started_at (datetime.datetime | Unset): The start of the agent.
        ended_at (datetime.datetime | Unset): The end of the agent.
        finished_at (datetime.datetime | Unset): The end of the attempt.
        result (TaskResult | Unset):
        check (TaskCheck | Unset):
        branch (str | Unset): The branch that a pick made last.
    """

    number: int
    agent: str
    sandbox: str
    state: TaskState
    sandbox_id: str | Unset = UNSET
    exit_code: int | Unset = UNSET
    error: str | Unset = UNSET
    hint: str | Unset = UNSET
    started_at: datetime.datetime | Unset = UNSET
    ended_at: datetime.datetime | Unset = UNSET
    finished_at: datetime.datetime | Unset = UNSET
    result: TaskResult | Unset = UNSET
    check: TaskCheck | Unset = UNSET
    branch: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        number = self.number

        agent = self.agent

        sandbox = self.sandbox

        state = self.state.value

        sandbox_id = self.sandbox_id

        exit_code = self.exit_code

        error = self.error

        hint = self.hint

        started_at: str | Unset = UNSET
        if not isinstance(self.started_at, Unset):
            started_at = self.started_at.isoformat()

        ended_at: str | Unset = UNSET
        if not isinstance(self.ended_at, Unset):
            ended_at = self.ended_at.isoformat()

        finished_at: str | Unset = UNSET
        if not isinstance(self.finished_at, Unset):
            finished_at = self.finished_at.isoformat()

        result: dict[str, Any] | Unset = UNSET
        if not isinstance(self.result, Unset):
            result = self.result.to_dict()

        check: dict[str, Any] | Unset = UNSET
        if not isinstance(self.check, Unset):
            check = self.check.to_dict()

        branch = self.branch

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "number": number,
                "agent": agent,
                "sandbox": sandbox,
                "state": state,
            }
        )
        if sandbox_id is not UNSET:
            field_dict["sandbox_id"] = sandbox_id
        if exit_code is not UNSET:
            field_dict["exit_code"] = exit_code
        if error is not UNSET:
            field_dict["error"] = error
        if hint is not UNSET:
            field_dict["hint"] = hint
        if started_at is not UNSET:
            field_dict["started_at"] = started_at
        if ended_at is not UNSET:
            field_dict["ended_at"] = ended_at
        if finished_at is not UNSET:
            field_dict["finished_at"] = finished_at
        if result is not UNSET:
            field_dict["result"] = result
        if check is not UNSET:
            field_dict["check"] = check
        if branch is not UNSET:
            field_dict["branch"] = branch

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.task_check import TaskCheck  # noqa: PLC0415
        from ..models.task_result import TaskResult  # noqa: PLC0415

        d = dict(src_dict)
        number = d.pop("number")

        agent = d.pop("agent")

        sandbox = d.pop("sandbox")

        state = TaskState(d.pop("state"))

        sandbox_id = d.pop("sandbox_id", UNSET)

        exit_code = d.pop("exit_code", UNSET)

        error = d.pop("error", UNSET)

        hint = d.pop("hint", UNSET)

        _started_at = d.pop("started_at", UNSET)
        started_at: datetime.datetime | Unset
        if isinstance(_started_at, Unset):
            started_at = UNSET
        else:
            started_at = datetime.datetime.fromisoformat(_started_at)

        _ended_at = d.pop("ended_at", UNSET)
        ended_at: datetime.datetime | Unset
        if isinstance(_ended_at, Unset):
            ended_at = UNSET
        else:
            ended_at = datetime.datetime.fromisoformat(_ended_at)

        _finished_at = d.pop("finished_at", UNSET)
        finished_at: datetime.datetime | Unset
        if isinstance(_finished_at, Unset):
            finished_at = UNSET
        else:
            finished_at = datetime.datetime.fromisoformat(_finished_at)

        _result = d.pop("result", UNSET)
        result: TaskResult | Unset
        if isinstance(_result, Unset):
            result = UNSET
        else:
            result = TaskResult.from_dict(_result)

        _check = d.pop("check", UNSET)
        check: TaskCheck | Unset
        if isinstance(_check, Unset):
            check = UNSET
        else:
            check = TaskCheck.from_dict(_check)

        branch = d.pop("branch", UNSET)

        task_attempt = cls(
            number=number,
            agent=agent,
            sandbox=sandbox,
            state=state,
            sandbox_id=sandbox_id,
            exit_code=exit_code,
            error=error,
            hint=hint,
            started_at=started_at,
            ended_at=ended_at,
            finished_at=finished_at,
            result=result,
            check=check,
            branch=branch,
        )

        task_attempt.additional_properties = d
        return task_attempt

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
