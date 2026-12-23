from enum import StrEnum


class SandboxDisplayState(StrEnum):
    SANDBOX_DISPLAY_STATE_FAILED = "failed"
    SANDBOX_DISPLAY_STATE_OFF = "off"
    SANDBOX_DISPLAY_STATE_READY = "ready"
    SANDBOX_DISPLAY_STATE_STARTING = "starting"

    def __str__(self) -> str:
        return str(self.value)
