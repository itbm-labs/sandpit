from enum import StrEnum


class SandboxRepair(StrEnum):
    SANDBOX_REPAIR_CREATE = "create"
    SANDBOX_REPAIR_RECREATE = "recreate"
    SANDBOX_REPAIR_REMOVE = "remove"
    SANDBOX_REPAIR_STATE_FILE = "state-file"

    def __str__(self) -> str:
        return str(self.value)
