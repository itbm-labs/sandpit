from enum import StrEnum


class DaemonSettingsUpdateAgentConfig(StrEnum):
    OFF = "off"
    SHARE = "share"

    def __str__(self) -> str:
        return str(self.value)
