from enum import StrEnum


class SettingSource(StrEnum):
    SETTING_SOURCE_DEFAULT = "default"
    SETTING_SOURCE_ENVIRONMENT = "environment"
    SETTING_SOURCE_FILE = "file"
    SETTING_SOURCE_ORGANISATION = "organisation"
    SETTING_SOURCE_SYSTEM = "system"

    def __str__(self) -> str:
        return str(self.value)
