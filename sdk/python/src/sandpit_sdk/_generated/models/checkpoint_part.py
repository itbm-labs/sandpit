from enum import StrEnum


class CheckpointPart(StrEnum):
    CHECKPOINT_PART_DISK = "disk"
    CHECKPOINT_PART_WORKSPACE = "workspace"

    def __str__(self) -> str:
        return str(self.value)
