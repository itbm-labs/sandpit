from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.exec_create_env import ExecCreateEnv


T = TypeVar("T", bound="ExecCreate")


@_attrs_define
class ExecCreate:
    """
    Attributes:
        agent (bool | Unset): Use the agent session of the sandbox. The daemon ignores `cmd`. Default: False.
        agent_args (list[str] | Unset): With `agent`: the arguments of the agent for this run. They take
            the place of the `agent_args` of the sandbox, and an empty list
            gives no arguments. The sandbox does not keep them.
        resume (bool | Unset): With `agent`: continue the last conversation of the agent in the
            folder of the sandbox. When the sandbox has no conversation, or
            the agent cannot continue one, the agent starts a new
            conversation, and `resumed` of the answer is false. The default
            is false.
        prompt (str | Unset): With `agent`: run this one task with no terminal, and end. The
            agent gets the prompt with its own command for a script, for
            example `claude -p`. An agent with no such command gives
            `invalid_argument`.
        headless (bool | Unset): With `agent`: run the command of the agent as a command of its
            own, with no terminal. `prompt` needs no `headless`. The default
            is false.
        cmd (list[str] | Unset):
        env (ExecCreateEnv | Unset):
        workdir (str | Unset):
        user (str | Unset): User name or UID in the guest. The default is the agent user.
        tty (bool | Unset):  Default: False.
        stdin (bool | Unset):  Default: False.
        cols (int | Unset):
        rows (int | Unset):
        detach (bool | Unset): Start the command now. Output goes to a buffer until a client attaches. Default: False.
    """

    agent: bool | Unset = False
    agent_args: list[str] | Unset = UNSET
    resume: bool | Unset = UNSET
    prompt: str | Unset = UNSET
    headless: bool | Unset = UNSET
    cmd: list[str] | Unset = UNSET
    env: ExecCreateEnv | Unset = UNSET
    workdir: str | Unset = UNSET
    user: str | Unset = UNSET
    tty: bool | Unset = False
    stdin: bool | Unset = False
    cols: int | Unset = UNSET
    rows: int | Unset = UNSET
    detach: bool | Unset = False
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        agent = self.agent

        agent_args: list[str] | Unset = UNSET
        if not isinstance(self.agent_args, Unset):
            agent_args = self.agent_args

        resume = self.resume

        prompt = self.prompt

        headless = self.headless

        cmd: list[str] | Unset = UNSET
        if not isinstance(self.cmd, Unset):
            cmd = self.cmd

        env: dict[str, Any] | Unset = UNSET
        if not isinstance(self.env, Unset):
            env = self.env.to_dict()

        workdir = self.workdir

        user = self.user

        tty = self.tty

        stdin = self.stdin

        cols = self.cols

        rows = self.rows

        detach = self.detach

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({})
        if agent is not UNSET:
            field_dict["agent"] = agent
        if agent_args is not UNSET:
            field_dict["agent_args"] = agent_args
        if resume is not UNSET:
            field_dict["resume"] = resume
        if prompt is not UNSET:
            field_dict["prompt"] = prompt
        if headless is not UNSET:
            field_dict["headless"] = headless
        if cmd is not UNSET:
            field_dict["cmd"] = cmd
        if env is not UNSET:
            field_dict["env"] = env
        if workdir is not UNSET:
            field_dict["workdir"] = workdir
        if user is not UNSET:
            field_dict["user"] = user
        if tty is not UNSET:
            field_dict["tty"] = tty
        if stdin is not UNSET:
            field_dict["stdin"] = stdin
        if cols is not UNSET:
            field_dict["cols"] = cols
        if rows is not UNSET:
            field_dict["rows"] = rows
        if detach is not UNSET:
            field_dict["detach"] = detach

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.exec_create_env import ExecCreateEnv  # noqa: PLC0415

        d = dict(src_dict)
        agent = d.pop("agent", UNSET)

        agent_args = cast(list[str], d.pop("agent_args", UNSET))

        resume = d.pop("resume", UNSET)

        prompt = d.pop("prompt", UNSET)

        headless = d.pop("headless", UNSET)

        cmd = cast(list[str], d.pop("cmd", UNSET))

        _env = d.pop("env", UNSET)
        env: ExecCreateEnv | Unset
        if isinstance(_env, Unset):
            env = UNSET
        else:
            env = ExecCreateEnv.from_dict(_env)

        workdir = d.pop("workdir", UNSET)

        user = d.pop("user", UNSET)

        tty = d.pop("tty", UNSET)

        stdin = d.pop("stdin", UNSET)

        cols = d.pop("cols", UNSET)

        rows = d.pop("rows", UNSET)

        detach = d.pop("detach", UNSET)

        exec_create = cls(
            agent=agent,
            agent_args=agent_args,
            resume=resume,
            prompt=prompt,
            headless=headless,
            cmd=cmd,
            env=env,
            workdir=workdir,
            user=user,
            tty=tty,
            stdin=stdin,
            cols=cols,
            rows=rows,
            detach=detach,
        )

        exec_create.additional_properties = d
        return exec_create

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
