from enum import StrEnum


class CheckpointChangeKind(StrEnum):
    CHECKPOINT_CHANGE_KIND_ADDED = "added"
    CHECKPOINT_CHANGE_KIND_DELETED = "deleted"
    CHECKPOINT_CHANGE_KIND_MODIFIED = "modified"

    def __str__(self) -> str:
        return str(self.value)
