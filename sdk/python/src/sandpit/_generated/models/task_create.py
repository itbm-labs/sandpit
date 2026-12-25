from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.sandbox_create import SandboxCreate


T = TypeVar("T", bound="TaskCreate")


@_attrs_define
class TaskCreate:
    """
    Attributes:
        prompt (str): The work for the agents. It must not start with `-`.
        sandbox (SandboxCreate):
        name (str | Unset): The name of the task: lower case letters, digits and hyphens. The
            default comes from the prompt. The sandboxes have the names
            `<name>-1`, `<name>-2` and so on.
        agents (list[str] | Unset): The agents. The default is the agent of `sandbox`.
        count (int | Unset): The number of attempts for each agent. A task has at most 16 attempts. Default: 1.
        check (str | Unset): A shell command that runs in the sandbox after the agent, for
            example `make test`. Its exit code is in the result.
        parallel (int | Unset): The largest number of attempts of this task that run at the same time.
        timeout_s (int | Unset): The time limit of the agent in seconds. The check command has the same limit. Default:
            7200.
        keep_running (bool | Unset): Do not stop the sandboxes after the end. Default: False.
    """

    prompt: str
    sandbox: SandboxCreate
    name: str | Unset = UNSET
    agents: list[str] | Unset = UNSET
    count: int | Unset = 1
    check: str | Unset = UNSET
    parallel: int | Unset = UNSET
    timeout_s: int | Unset = 7200
    keep_running: bool | Unset = False
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        prompt = self.prompt

        sandbox = self.sandbox.to_dict()

        name = self.name

        agents: list[str] | Unset = UNSET
        if not isinstance(self.agents, Unset):
            agents = self.agents

        count = self.count

        check = self.check

        parallel = self.parallel

        timeout_s = self.timeout_s

        keep_running = self.keep_running

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "prompt": prompt,
                "sandbox": sandbox,
            }
        )
        if name is not UNSET:
            field_dict["name"] = name
        if agents is not UNSET:
            field_dict["agents"] = agents
        if count is not UNSET:
            field_dict["count"] = count
        if check is not UNSET:
            field_dict["check"] = check
        if parallel is not UNSET:
            field_dict["parallel"] = parallel
        if timeout_s is not UNSET:
            field_dict["timeout_s"] = timeout_s
        if keep_running is not UNSET:
            field_dict["keep_running"] = keep_running

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.sandbox_create import SandboxCreate  # noqa: PLC0415

        d = dict(src_dict)
        prompt = d.pop("prompt")

        sandbox = SandboxCreate.from_dict(d.pop("sandbox"))

        name = d.pop("name", UNSET)

        agents = cast(list[str], d.pop("agents", UNSET))

        count = d.pop("count", UNSET)

        check = d.pop("check", UNSET)

        parallel = d.pop("parallel", UNSET)

        timeout_s = d.pop("timeout_s", UNSET)

        keep_running = d.pop("keep_running", UNSET)

        task_create = cls(
            prompt=prompt,
            sandbox=sandbox,
            name=name,
            agents=agents,
            count=count,
            check=check,
            parallel=parallel,
            timeout_s=timeout_s,
            keep_running=keep_running,
        )

        task_create.additional_properties = d
        return task_create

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
