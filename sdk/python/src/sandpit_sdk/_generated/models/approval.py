from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.approval_kind import ApprovalKind
from ..models.approval_state import ApprovalState
from ..models.path_type import PathType
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.browser_approval import BrowserApproval
    from ..models.kit_approval import KitApproval
    from ..models.process_info import ProcessInfo
    from ..models.ssh_sign_request import SSHSignRequest


T = TypeVar("T", bound="Approval")


@_attrs_define
class Approval:
    """
    Attributes:
        id (str):
        sandbox (str):
        host (str): The host of a `network` or `browser` approval. Empty for `ssh-sign` and `kit`.
        port (int): The port of a `network` approval. 0 for `ssh-sign` and `kit`.
        state (ApprovalState):
        created_at (datetime.datetime):
        expires_at (datetime.datetime):
        kind (ApprovalKind | Unset): What an approval is for. `network`: a connection to a host that no
            rule allows. `ssh-sign`: a signature with a forwarded SSH key.
            `browser`: a URL that a program in the sandbox wants to open in the
            browser of the host, and that is not a known login URL. A `browser`
            approval allows only the scopes `once` and `sandbox`. `kit`: the
            kits of a new or recreated sandbox ask for more than their grant.
            A `kit` approval allows only the scopes `once` and `always`.
        ip (str | Unset):
        path_type (PathType | Unset): How the connection reached the gateway. `mirror` is a request of the
            guest to the registry mirror (`registry.sandpit.internal:5000`).
            `mcp` is a record of the MCP gateway: a connection of the daemon to
            a remote MCP server for the sandbox, or a record of the kind
            `mcp-call` for a tool call, a prompt or a resource read. A guest
            request to `mcp.sandpit.internal:8811` itself gets no record. A
            refused one has the path type `tcp` or `forward`. `host-port` is a
            connection from a guest port to a host port of a kit
            (`host-port@1`). `udp` is dropped UDP packets other than DNS, and
            `icmp` is dropped ICMP echo requests (`ping`).
        process (ProcessInfo | Unset):
        ssh (SSHSignRequest | Unset): A signature request through the forwarded SSH agent. The daemon reads
            `purpose`, `user`, `namespace` and `server_host_key` from the data to
            sign. That data comes from the guest, so these fields are untrusted.
        browser (BrowserApproval | Unset): A URL that a program in the sandbox wants to open in the browser of
            the host. The URL comes from the guest, so it is untrusted. Show it
            only as escaped text.
        kit (KitApproval | Unset): The kits of a `kit` approval. The display name and the widenings
            come partly from the kits, so they are untrusted. Show them only as
            escaped text.
        warning (str | Unset): A warning to show, for example for a wildcard.
    """

    id: str
    sandbox: str
    host: str
    port: int
    state: ApprovalState
    created_at: datetime.datetime
    expires_at: datetime.datetime
    kind: ApprovalKind | Unset = UNSET
    ip: str | Unset = UNSET
    path_type: PathType | Unset = UNSET
    process: ProcessInfo | Unset = UNSET
    ssh: SSHSignRequest | Unset = UNSET
    browser: BrowserApproval | Unset = UNSET
    kit: KitApproval | Unset = UNSET
    warning: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        id = self.id

        sandbox = self.sandbox

        host = self.host

        port = self.port

        state = self.state.value

        created_at = self.created_at.isoformat()

        expires_at = self.expires_at.isoformat()

        kind: str | Unset = UNSET
        if not isinstance(self.kind, Unset):
            kind = self.kind.value

        ip = self.ip

        path_type: str | Unset = UNSET
        if not isinstance(self.path_type, Unset):
            path_type = self.path_type.value

        process: dict[str, Any] | Unset = UNSET
        if not isinstance(self.process, Unset):
            process = self.process.to_dict()

        ssh: dict[str, Any] | Unset = UNSET
        if not isinstance(self.ssh, Unset):
            ssh = self.ssh.to_dict()

        browser: dict[str, Any] | Unset = UNSET
        if not isinstance(self.browser, Unset):
            browser = self.browser.to_dict()

        kit: dict[str, Any] | Unset = UNSET
        if not isinstance(self.kit, Unset):
            kit = self.kit.to_dict()

        warning = self.warning

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "id": id,
                "sandbox": sandbox,
                "host": host,
                "port": port,
                "state": state,
                "created_at": created_at,
                "expires_at": expires_at,
            }
        )
        if kind is not UNSET:
            field_dict["kind"] = kind
        if ip is not UNSET:
            field_dict["ip"] = ip
        if path_type is not UNSET:
            field_dict["path_type"] = path_type
        if process is not UNSET:
            field_dict["process"] = process
        if ssh is not UNSET:
            field_dict["ssh"] = ssh
        if browser is not UNSET:
            field_dict["browser"] = browser
        if kit is not UNSET:
            field_dict["kit"] = kit
        if warning is not UNSET:
            field_dict["warning"] = warning

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.browser_approval import BrowserApproval  # noqa: PLC0415
        from ..models.kit_approval import KitApproval  # noqa: PLC0415
        from ..models.process_info import ProcessInfo  # noqa: PLC0415
        from ..models.ssh_sign_request import SSHSignRequest  # noqa: PLC0415

        d = dict(src_dict)
        id = d.pop("id")

        sandbox = d.pop("sandbox")

        host = d.pop("host")

        port = d.pop("port")

        state = ApprovalState(d.pop("state"))

        created_at = datetime.datetime.fromisoformat(d.pop("created_at"))

        expires_at = datetime.datetime.fromisoformat(d.pop("expires_at"))

        _kind = d.pop("kind", UNSET)
        kind: ApprovalKind | Unset
        if isinstance(_kind, Unset):
            kind = UNSET
        else:
            kind = ApprovalKind(_kind)

        ip = d.pop("ip", UNSET)

        _path_type = d.pop("path_type", UNSET)
        path_type: PathType | Unset
        if isinstance(_path_type, Unset):
            path_type = UNSET
        else:
            path_type = PathType(_path_type)

        _process = d.pop("process", UNSET)
        process: ProcessInfo | Unset
        if isinstance(_process, Unset):
            process = UNSET
        else:
            process = ProcessInfo.from_dict(_process)

        _ssh = d.pop("ssh", UNSET)
        ssh: SSHSignRequest | Unset
        if isinstance(_ssh, Unset):
            ssh = UNSET
        else:
            ssh = SSHSignRequest.from_dict(_ssh)

        _browser = d.pop("browser", UNSET)
        browser: BrowserApproval | Unset
        if isinstance(_browser, Unset):
            browser = UNSET
        else:
            browser = BrowserApproval.from_dict(_browser)

        _kit = d.pop("kit", UNSET)
        kit: KitApproval | Unset
        if isinstance(_kit, Unset):
            kit = UNSET
        else:
            kit = KitApproval.from_dict(_kit)

        warning = d.pop("warning", UNSET)

        approval = cls(
            id=id,
            sandbox=sandbox,
            host=host,
            port=port,
            state=state,
            created_at=created_at,
            expires_at=expires_at,
            kind=kind,
            ip=ip,
            path_type=path_type,
            process=process,
            ssh=ssh,
            browser=browser,
            kit=kit,
            warning=warning,
        )

        approval.additional_properties = d
        return approval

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
