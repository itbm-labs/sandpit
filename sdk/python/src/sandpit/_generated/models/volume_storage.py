from enum import StrEnum


class VolumeStorage(StrEnum):
    VOLUME_STORAGE_BLOCK = "block"
    VOLUME_STORAGE_TMPFS = "tmpfs"

    def __str__(self) -> str:
        return str(self.value)
