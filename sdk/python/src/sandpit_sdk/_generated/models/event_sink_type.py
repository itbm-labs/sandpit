from enum import StrEnum


class EventSinkType(StrEnum):
    EVENT_SINK_TYPE_HTTP = "http"
    EVENT_SINK_TYPE_JSONL = "jsonl"
    EVENT_SINK_TYPE_OTLP = "otlp"
    EVENT_SINK_TYPE_SYSLOG = "syslog"

    def __str__(self) -> str:
        return str(self.value)
