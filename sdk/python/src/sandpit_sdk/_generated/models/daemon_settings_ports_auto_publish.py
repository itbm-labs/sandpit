from enum import StrEnum


class DaemonSettingsPortsAutoPublish(StrEnum):
    PORTS_AUTO_PUBLISH_ASK = "ask"
    PORTS_AUTO_PUBLISH_OFF = "off"
    PORTS_AUTO_PUBLISH_ON = "on"

    def __str__(self) -> str:
        return str(self.value)
