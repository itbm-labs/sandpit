from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="HistoryEntry")


@_attrs_define
class HistoryEntry:
    """A conversation of an agent that the daemon keeps on the host. The
    title, the time of the start and the number of the messages come
    from the sandbox, so they are untrusted.

        Attributes:
            id (str):
            agent (str):
            session (str): The ID that the agent gave to the conversation.
            sandbox_id (str):
            sandbox (str): The name of the sandbox. The sandbox can be removed already.
            updated_at (datetime.datetime): The last change in the sandbox.
            saved_at (datetime.datetime): The time when the daemon got the last change. The limit `history.max_age` counts
                from here.
            size_bytes (int):
            can_continue (bool): True when the command of the agent that continues the last
                conversation can open this one. It is false for a conversation
                of another folder of the sandbox, and for one that Claude Code
                made with no terminal.
            transcript (bool): True when `getHistoryTranscript` can show the conversation.
            workspace (str | Unset): The workspace path of the sandbox on the host.
            title (str | Unset): The title that the agent gave, or the first line of the first message. Sandpit removed the
                control characters.
            messages (int | Unset): The number of the messages of the user and of the agent.
            started_at (datetime.datetime | Unset):
            can_continue_prompt (bool | Unset): True when the agent can open this conversation as its last one
                in a run with a task and no terminal (`prompt` and `resume` of
                `ExecCreate`). An earlier daemon does not give it.
    """

    id: str
    agent: str
    session: str
    sandbox_id: str
    sandbox: str
    updated_at: datetime.datetime
    saved_at: datetime.datetime
    size_bytes: int
    can_continue: bool
    transcript: bool
    workspace: str | Unset = UNSET
    title: str | Unset = UNSET
    messages: int | Unset = UNSET
    started_at: datetime.datetime | Unset = UNSET
    can_continue_prompt: bool | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        id = self.id

        agent = self.agent

        session = self.session

        sandbox_id = self.sandbox_id

        sandbox = self.sandbox

        updated_at = self.updated_at.isoformat()

        saved_at = self.saved_at.isoformat()

        size_bytes = self.size_bytes

        can_continue = self.can_continue

        transcript = self.transcript

        workspace = self.workspace

        title = self.title

        messages = self.messages

        started_at: str | Unset = UNSET
        if not isinstance(self.started_at, Unset):
            started_at = self.started_at.isoformat()

        can_continue_prompt = self.can_continue_prompt

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "id": id,
                "agent": agent,
                "session": session,
                "sandbox_id": sandbox_id,
                "sandbox": sandbox,
                "updated_at": updated_at,
                "saved_at": saved_at,
                "size_bytes": size_bytes,
                "can_continue": can_continue,
                "transcript": transcript,
            }
        )
        if workspace is not UNSET:
            field_dict["workspace"] = workspace
        if title is not UNSET:
            field_dict["title"] = title
        if messages is not UNSET:
            field_dict["messages"] = messages
        if started_at is not UNSET:
            field_dict["started_at"] = started_at
        if can_continue_prompt is not UNSET:
            field_dict["can_continue_prompt"] = can_continue_prompt

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        id = d.pop("id")

        agent = d.pop("agent")

        session = d.pop("session")

        sandbox_id = d.pop("sandbox_id")

        sandbox = d.pop("sandbox")

        updated_at = datetime.datetime.fromisoformat(d.pop("updated_at"))

        saved_at = datetime.datetime.fromisoformat(d.pop("saved_at"))

        size_bytes = d.pop("size_bytes")

        can_continue = d.pop("can_continue")

        transcript = d.pop("transcript")

        workspace = d.pop("workspace", UNSET)

        title = d.pop("title", UNSET)

        messages = d.pop("messages", UNSET)

        _started_at = d.pop("started_at", UNSET)
        started_at: datetime.datetime | Unset
        if isinstance(_started_at, Unset):
            started_at = UNSET
        else:
            started_at = datetime.datetime.fromisoformat(_started_at)

        can_continue_prompt = d.pop("can_continue_prompt", UNSET)

        history_entry = cls(
            id=id,
            agent=agent,
            session=session,
            sandbox_id=sandbox_id,
            sandbox=sandbox,
            updated_at=updated_at,
            saved_at=saved_at,
            size_bytes=size_bytes,
            can_continue=can_continue,
            transcript=transcript,
            workspace=workspace,
            title=title,
            messages=messages,
            started_at=started_at,
            can_continue_prompt=can_continue_prompt,
        )

        history_entry.additional_properties = d
        return history_entry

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
