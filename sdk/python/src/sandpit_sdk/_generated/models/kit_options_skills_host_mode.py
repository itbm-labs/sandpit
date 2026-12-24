from enum import StrEnum


class KitOptionsSkillsHostMode(StrEnum):
    KIT_OPTIONS_SKILLS_HOST_MODE_OFF = "off"
    KIT_OPTIONS_SKILLS_HOST_MODE_READONLY = "readonly"

    def __str__(self) -> str:
        return str(self.value)
