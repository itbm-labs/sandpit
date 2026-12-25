from enum import StrEnum


class CheckpointReason(StrEnum):
    CHECKPOINT_REASON_APPLY = "apply"
    CHECKPOINT_REASON_MANUAL = "manual"
    CHECKPOINT_REASON_RESTORE = "restore"
    CHECKPOINT_REASON_RUN = "run"

    def __str__(self) -> str:
        return str(self.value)
