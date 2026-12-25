from enum import StrEnum


class PortState(StrEnum):
    PORT_STATE_FAILED = "failed"
    PORT_STATE_LISTENING = "listening"
    PORT_STATE_STOPPED = "stopped"

    def __str__(self) -> str:
        return str(self.value)
