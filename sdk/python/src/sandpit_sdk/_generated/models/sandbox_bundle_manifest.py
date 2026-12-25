from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.sandbox_bundle_manifest_format import SandboxBundleManifestFormat
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.bundle_disk import BundleDisk
    from ..models.bundle_extensions import BundleExtensions
    from ..models.bundle_sandbox import BundleSandbox
    from ..models.bundle_source import BundleSource
    from ..models.policy_rule import PolicyRule


T = TypeVar("T", bound="SandboxBundleManifest")


@_attrs_define
class SandboxBundleManifest:
    """The first member of a move bundle (`sandpit-move.json`, at most
    1 MiB). It has the names of the secrets, never their values.

        Attributes:
            format_ (SandboxBundleManifestFormat):
            source (BundleSource): The daemon that made a move bundle.
            sandbox (BundleSandbox): The settings of the sandbox in a move bundle.
            disk (BundleDisk):
            services (list[str] | Unset): The names of the credential services of the sandbox.
            custom_secrets (list[str] | Unset): The names of the global custom secrets that the sandbox uses.
            sandbox_secrets (list[str] | Unset): The names of the secrets in the scope of the sandbox.
            rules (list[PolicyRule] | Unset): The policy rules in the scope of the sandbox.
            template_bytes (int | Unset):
            docker_data (bool | Unset): True when the disk has Docker data of the sandbox.
            review_changes (int | Unset): The number of changes of a sandbox in review mode that are not applied.
            extensions (BundleExtensions | Unset):
    """

    format_: SandboxBundleManifestFormat
    source: BundleSource
    sandbox: BundleSandbox
    disk: BundleDisk
    services: list[str] | Unset = UNSET
    custom_secrets: list[str] | Unset = UNSET
    sandbox_secrets: list[str] | Unset = UNSET
    rules: list[PolicyRule] | Unset = UNSET
    template_bytes: int | Unset = UNSET
    docker_data: bool | Unset = UNSET
    review_changes: int | Unset = UNSET
    extensions: BundleExtensions | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    @property
    def format(self) -> SandboxBundleManifestFormat:
        """The JSON name of the field format_ (read-only)."""
        return self.format_

    def to_dict(self) -> dict[str, Any]:
        format_ = self.format_.value

        source = self.source.to_dict()

        sandbox = self.sandbox.to_dict()

        disk = self.disk.to_dict()

        services: list[str] | Unset = UNSET
        if not isinstance(self.services, Unset):
            services = self.services

        custom_secrets: list[str] | Unset = UNSET
        if not isinstance(self.custom_secrets, Unset):
            custom_secrets = self.custom_secrets

        sandbox_secrets: list[str] | Unset = UNSET
        if not isinstance(self.sandbox_secrets, Unset):
            sandbox_secrets = self.sandbox_secrets

        rules: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.rules, Unset):
            rules = []
            for rules_item_data in self.rules:
                rules_item = rules_item_data.to_dict()
                rules.append(rules_item)

        template_bytes = self.template_bytes

        docker_data = self.docker_data

        review_changes = self.review_changes

        extensions: dict[str, Any] | Unset = UNSET
        if not isinstance(self.extensions, Unset):
            extensions = self.extensions.to_dict()

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "format": format_,
                "source": source,
                "sandbox": sandbox,
                "disk": disk,
            }
        )
        if services is not UNSET:
            field_dict["services"] = services
        if custom_secrets is not UNSET:
            field_dict["custom_secrets"] = custom_secrets
        if sandbox_secrets is not UNSET:
            field_dict["sandbox_secrets"] = sandbox_secrets
        if rules is not UNSET:
            field_dict["rules"] = rules
        if template_bytes is not UNSET:
            field_dict["template_bytes"] = template_bytes
        if docker_data is not UNSET:
            field_dict["docker_data"] = docker_data
        if review_changes is not UNSET:
            field_dict["review_changes"] = review_changes
        if extensions is not UNSET:
            field_dict["extensions"] = extensions

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.bundle_disk import BundleDisk  # noqa: PLC0415
        from ..models.bundle_extensions import BundleExtensions  # noqa: PLC0415
        from ..models.bundle_sandbox import BundleSandbox  # noqa: PLC0415
        from ..models.bundle_source import BundleSource  # noqa: PLC0415
        from ..models.policy_rule import PolicyRule  # noqa: PLC0415

        d = dict(src_dict)
        format_ = SandboxBundleManifestFormat(d.pop("format"))

        source = BundleSource.from_dict(d.pop("source"))

        sandbox = BundleSandbox.from_dict(d.pop("sandbox"))

        disk = BundleDisk.from_dict(d.pop("disk"))

        services = cast(list[str], d.pop("services", UNSET))

        custom_secrets = cast(list[str], d.pop("custom_secrets", UNSET))

        sandbox_secrets = cast(list[str], d.pop("sandbox_secrets", UNSET))

        _rules = d.pop("rules", UNSET)
        rules: list[PolicyRule] | Unset = UNSET
        if _rules is not UNSET:
            rules = []
            for rules_item_data in _rules:
                rules_item = PolicyRule.from_dict(rules_item_data)

                rules.append(rules_item)

        template_bytes = d.pop("template_bytes", UNSET)

        docker_data = d.pop("docker_data", UNSET)

        review_changes = d.pop("review_changes", UNSET)

        _extensions = d.pop("extensions", UNSET)
        extensions: BundleExtensions | Unset
        if isinstance(_extensions, Unset):
            extensions = UNSET
        else:
            extensions = BundleExtensions.from_dict(_extensions)

        sandbox_bundle_manifest = cls(
            format_=format_,
            source=source,
            sandbox=sandbox,
            disk=disk,
            services=services,
            custom_secrets=custom_secrets,
            sandbox_secrets=sandbox_secrets,
            rules=rules,
            template_bytes=template_bytes,
            docker_data=docker_data,
            review_changes=review_changes,
            extensions=extensions,
        )

        sandbox_bundle_manifest.additional_properties = d
        return sandbox_bundle_manifest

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
