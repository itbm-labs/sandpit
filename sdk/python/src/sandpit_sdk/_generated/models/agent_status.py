from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.agent_state import AgentState
from ..models.agent_status_source import AgentStatusSource
from ..types import UNSET, Unset

T = TypeVar("T", bound="AgentStatus")


@_attrs_define
class AgentStatus:
    """The state of the agent of a running sandbox. It comes from programs
    in the sandbox, so use it only as information for the user. It is
    not set when the sandbox does not run, before the agent starts, and
    when the sandbox started with an older version of Sandpit.

        Attributes:
            state (AgentState): What the agent of a sandbox does now:

                - `starting`: the agent program started.
                - `working`: the agent works on a task.
                - `waiting-input`: the agent asked a question and waits for the
                  answer of the user.
                - `waiting-permission`: the agent waits for the permission of the
                  user to use a tool.
                - `finished`: the agent completed its task, or its program ended
                  with no error.
                - `failed`: an error stopped the task, or the program of the agent
                  ended with an error.
                - `idle`: the agent has no task.
            since (datetime.datetime): The start of the state.
            source (AgentStatusSource): How Sandpit knows the state. `hook`: a hook of the agent
                program. `terminal`: a notification in the terminal output.
                `process`: the end of the program or a command of a shell.
                `output`: the terminal output goes on, or it stopped.
            guess (bool): True when the state can be wrong, for example because the agent
                only stopped its output. For `waiting-permission`, a hook of the
                user can still allow the tool call.
            message (str | Unset): A short text of the agent in one line, for example its question or the first line of its
                answer. Sandpit removed the control characters.
    """

    state: AgentState
    since: datetime.datetime
    source: AgentStatusSource
    guess: bool
    message: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        state = self.state.value

        since = self.since.isoformat()

        source = self.source.value

        guess = self.guess

        message = self.message

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "state": state,
                "since": since,
                "source": source,
                "guess": guess,
            }
        )
        if message is not UNSET:
            field_dict["message"] = message

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        state = AgentState(d.pop("state"))

        since = datetime.datetime.fromisoformat(d.pop("since"))

        source = AgentStatusSource(d.pop("source"))

        guess = d.pop("guess")

        message = d.pop("message", UNSET)

        agent_status = cls(
            state=state,
            since=since,
            source=source,
            guess=guess,
            message=message,
        )

        agent_status.additional_properties = d
        return agent_status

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
