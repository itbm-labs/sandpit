from enum import StrEnum


class LogLevel(StrEnum):
    LOG_LEVEL_DEBUG = "debug"
    LOG_LEVEL_ERROR = "error"
    LOG_LEVEL_INFO = "info"
    LOG_LEVEL_WARN = "warn"

    def __str__(self) -> str:
        return str(self.value)
