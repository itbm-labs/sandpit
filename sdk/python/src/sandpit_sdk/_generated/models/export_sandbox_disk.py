from enum import StrEnum


class ExportSandboxDisk(StrEnum):
    EXPORT_SANDBOX_PARAMS_DISK_DISK_IMAGE = "disk-image"
    EXPORT_SANDBOX_PARAMS_DISK_ROOTFS_LAYER = "rootfs-layer"

    def __str__(self) -> str:
        return str(self.value)
