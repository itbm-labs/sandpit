from enum import StrEnum


class OrgSwitch(StrEnum):
    ORG_SWITCH_ALLOWED = "allowed"
    ORG_SWITCH_OFF = "off"

    def __str__(self) -> str:
        return str(self.value)
