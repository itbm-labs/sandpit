from enum import StrEnum


class UsageGroup(StrEnum):
    AGENT = "agent"
    DAY = "day"
    MODEL = "model"
    SANDBOX = "sandbox"

    def __str__(self) -> str:
        return str(self.value)
