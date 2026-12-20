from enum import StrEnum


class EventSinkFormat(StrEnum):
    EVENT_SINK_FORMAT_OCSF = "ocsf"
    EVENT_SINK_FORMAT_SANDPIT = "sandpit"

    def __str__(self) -> str:
        return str(self.value)
