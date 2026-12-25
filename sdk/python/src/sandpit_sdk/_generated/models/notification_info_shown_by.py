from enum import StrEnum


class NotificationInfoShownBy(StrEnum):
    NOTIFICATION_INFO_SHOWN_BY_APP = "app"
    NOTIFICATION_INFO_SHOWN_BY_DESKTOP = "desktop"
    NOTIFICATION_INFO_SHOWN_BY_NONE = "none"

    def __str__(self) -> str:
        return str(self.value)
