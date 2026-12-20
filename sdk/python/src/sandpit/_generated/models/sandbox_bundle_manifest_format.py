from enum import StrEnum


class SandboxBundleManifestFormat(StrEnum):
    SANDBOX_BUNDLE_MANIFEST_FORMAT_V1 = "sandpit-move/1"

    def __str__(self) -> str:
        return str(self.value)
