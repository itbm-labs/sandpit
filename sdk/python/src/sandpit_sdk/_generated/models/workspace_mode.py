from enum import StrEnum


class WorkspaceMode(StrEnum):
    CLONE = "clone"
    DIRECT = "direct"
    MOUNTLESS = "mountless"
    REVIEW = "review"

    def __str__(self) -> str:
        return str(self.value)
