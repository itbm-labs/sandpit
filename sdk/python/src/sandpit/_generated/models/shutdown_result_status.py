from enum import StrEnum


class ShutdownResultStatus(StrEnum):
    SHUTDOWN_RESULT_STATUS_STOPPING = "stopping"

    def __str__(self) -> str:
        return str(self.value)
