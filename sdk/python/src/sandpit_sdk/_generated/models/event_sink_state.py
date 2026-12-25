from enum import StrEnum


class EventSinkState(StrEnum):
    EVENT_SINK_STATE_DISABLED = "disabled"
    EVENT_SINK_STATE_FAILING = "failing"
    EVENT_SINK_STATE_OK = "ok"

    def __str__(self) -> str:
        return str(self.value)
