from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.org_switch import OrgSwitch
from ..types import UNSET, Unset

T = TypeVar("T", bound="OrgConstraints")


@_attrs_define
class OrgConstraints:
    """The limits that the organisation policy puts on the settings of the user. An empty list means no limit.

    Attributes:
        backends (list[str] | Unset): The backends that sandboxes can use.
        workspace_modes (list[str] | Unset): The workspace modes that sandboxes can use.
        ssh_agent (OrgSwitch | Unset): `allowed`: the user can use the feature. `off`: the organisation policy turns the
            feature off.
        browser_shim (OrgSwitch | Unset): `allowed`: the user can use the feature. `off`: the organisation policy turns
            the feature off.
        docker (OrgSwitch | Unset): `allowed`: the user can use the feature. `off`: the organisation policy turns the
            feature off.
        plugins (OrgSwitch | Unset): `allowed`: the user can use the feature. `off`: the organisation policy turns the
            feature off.
        display (OrgSwitch | Unset): `allowed`: the user can use the feature. `off`: the organisation policy turns the
            feature off.
        mirror_host_credentials (OrgSwitch | Unset): `allowed`: the user can use the feature. `off`: the organisation
            policy turns the feature off.
        helpers (list[str] | Unset): The credential helpers that secrets can use.
        import_env (OrgSwitch | Unset): `allowed`: the user can use the feature. `off`: the organisation policy turns
            the feature off.
        kits_allowed (list[str] | Unset): Patterns of the kit references that sandboxes can use.
        denied_kit_capabilities (list[str] | Unset): Kit capability types that sandboxes cannot use.
        signed_images (list[str] | Unset): Patterns of the kit and template references that need a signature of a key of
            the organisation policy.
        sinks (list[str] | Unset): The names of the event sinks of the organisation policy. The user cannot remove them.
    """

    backends: list[str] | Unset = UNSET
    workspace_modes: list[str] | Unset = UNSET
    ssh_agent: OrgSwitch | Unset = UNSET
    browser_shim: OrgSwitch | Unset = UNSET
    docker: OrgSwitch | Unset = UNSET
    plugins: OrgSwitch | Unset = UNSET
    display: OrgSwitch | Unset = UNSET
    mirror_host_credentials: OrgSwitch | Unset = UNSET
    helpers: list[str] | Unset = UNSET
    import_env: OrgSwitch | Unset = UNSET
    kits_allowed: list[str] | Unset = UNSET
    denied_kit_capabilities: list[str] | Unset = UNSET
    signed_images: list[str] | Unset = UNSET
    sinks: list[str] | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        backends: list[str] | Unset = UNSET
        if not isinstance(self.backends, Unset):
            backends = self.backends

        workspace_modes: list[str] | Unset = UNSET
        if not isinstance(self.workspace_modes, Unset):
            workspace_modes = self.workspace_modes

        ssh_agent: str | Unset = UNSET
        if not isinstance(self.ssh_agent, Unset):
            ssh_agent = self.ssh_agent.value

        browser_shim: str | Unset = UNSET
        if not isinstance(self.browser_shim, Unset):
            browser_shim = self.browser_shim.value

        docker: str | Unset = UNSET
        if not isinstance(self.docker, Unset):
            docker = self.docker.value

        plugins: str | Unset = UNSET
        if not isinstance(self.plugins, Unset):
            plugins = self.plugins.value

        display: str | Unset = UNSET
        if not isinstance(self.display, Unset):
            display = self.display.value

        mirror_host_credentials: str | Unset = UNSET
        if not isinstance(self.mirror_host_credentials, Unset):
            mirror_host_credentials = self.mirror_host_credentials.value

        helpers: list[str] | Unset = UNSET
        if not isinstance(self.helpers, Unset):
            helpers = self.helpers

        import_env: str | Unset = UNSET
        if not isinstance(self.import_env, Unset):
            import_env = self.import_env.value

        kits_allowed: list[str] | Unset = UNSET
        if not isinstance(self.kits_allowed, Unset):
            kits_allowed = self.kits_allowed

        denied_kit_capabilities: list[str] | Unset = UNSET
        if not isinstance(self.denied_kit_capabilities, Unset):
            denied_kit_capabilities = self.denied_kit_capabilities

        signed_images: list[str] | Unset = UNSET
        if not isinstance(self.signed_images, Unset):
            signed_images = self.signed_images

        sinks: list[str] | Unset = UNSET
        if not isinstance(self.sinks, Unset):
            sinks = self.sinks

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({})
        if backends is not UNSET:
            field_dict["backends"] = backends
        if workspace_modes is not UNSET:
            field_dict["workspace_modes"] = workspace_modes
        if ssh_agent is not UNSET:
            field_dict["ssh_agent"] = ssh_agent
        if browser_shim is not UNSET:
            field_dict["browser_shim"] = browser_shim
        if docker is not UNSET:
            field_dict["docker"] = docker
        if plugins is not UNSET:
            field_dict["plugins"] = plugins
        if display is not UNSET:
            field_dict["display"] = display
        if mirror_host_credentials is not UNSET:
            field_dict["mirror_host_credentials"] = mirror_host_credentials
        if helpers is not UNSET:
            field_dict["helpers"] = helpers
        if import_env is not UNSET:
            field_dict["import_env"] = import_env
        if kits_allowed is not UNSET:
            field_dict["kits_allowed"] = kits_allowed
        if denied_kit_capabilities is not UNSET:
            field_dict["denied_kit_capabilities"] = denied_kit_capabilities
        if signed_images is not UNSET:
            field_dict["signed_images"] = signed_images
        if sinks is not UNSET:
            field_dict["sinks"] = sinks

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        backends = cast(list[str], d.pop("backends", UNSET))

        workspace_modes = cast(list[str], d.pop("workspace_modes", UNSET))

        _ssh_agent = d.pop("ssh_agent", UNSET)
        ssh_agent: OrgSwitch | Unset
        if isinstance(_ssh_agent, Unset):
            ssh_agent = UNSET
        else:
            ssh_agent = OrgSwitch(_ssh_agent)

        _browser_shim = d.pop("browser_shim", UNSET)
        browser_shim: OrgSwitch | Unset
        if isinstance(_browser_shim, Unset):
            browser_shim = UNSET
        else:
            browser_shim = OrgSwitch(_browser_shim)

        _docker = d.pop("docker", UNSET)
        docker: OrgSwitch | Unset
        if isinstance(_docker, Unset):
            docker = UNSET
        else:
            docker = OrgSwitch(_docker)

        _plugins = d.pop("plugins", UNSET)
        plugins: OrgSwitch | Unset
        if isinstance(_plugins, Unset):
            plugins = UNSET
        else:
            plugins = OrgSwitch(_plugins)

        _display = d.pop("display", UNSET)
        display: OrgSwitch | Unset
        if isinstance(_display, Unset):
            display = UNSET
        else:
            display = OrgSwitch(_display)

        _mirror_host_credentials = d.pop("mirror_host_credentials", UNSET)
        mirror_host_credentials: OrgSwitch | Unset
        if isinstance(_mirror_host_credentials, Unset):
            mirror_host_credentials = UNSET
        else:
            mirror_host_credentials = OrgSwitch(_mirror_host_credentials)

        helpers = cast(list[str], d.pop("helpers", UNSET))

        _import_env = d.pop("import_env", UNSET)
        import_env: OrgSwitch | Unset
        if isinstance(_import_env, Unset):
            import_env = UNSET
        else:
            import_env = OrgSwitch(_import_env)

        kits_allowed = cast(list[str], d.pop("kits_allowed", UNSET))

        denied_kit_capabilities = cast(list[str], d.pop("denied_kit_capabilities", UNSET))

        signed_images = cast(list[str], d.pop("signed_images", UNSET))

        sinks = cast(list[str], d.pop("sinks", UNSET))

        org_constraints = cls(
            backends=backends,
            workspace_modes=workspace_modes,
            ssh_agent=ssh_agent,
            browser_shim=browser_shim,
            docker=docker,
            plugins=plugins,
            display=display,
            mirror_host_credentials=mirror_host_credentials,
            helpers=helpers,
            import_env=import_env,
            kits_allowed=kits_allowed,
            denied_kit_capabilities=denied_kit_capabilities,
            signed_images=signed_images,
            sinks=sinks,
        )

        org_constraints.additional_properties = d
        return org_constraints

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
