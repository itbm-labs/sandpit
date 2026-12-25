from enum import StrEnum


class GetEventsFormat(StrEnum):
    GET_EVENTS_PARAMS_FORMAT_OCSF = "ocsf"
    GET_EVENTS_PARAMS_FORMAT_SANDPIT = "sandpit"

    def __str__(self) -> str:
        return str(self.value)
