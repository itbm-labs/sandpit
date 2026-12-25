from enum import StrEnum


class SandboxLogSource(StrEnum):
    LOG_SOURCE_AGENT = "agent"
    LOG_SOURCE_HELPER = "helper"

    def __str__(self) -> str:
        return str(self.value)
