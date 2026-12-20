from enum import StrEnum


class Preset(StrEnum):
    ALLOW_ALL = "allow-all"
    BALANCED = "balanced"
    DENY_ALL = "deny-all"

    def __str__(self) -> str:
        return str(self.value)
