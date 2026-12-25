from enum import StrEnum


class RuleKind(StrEnum):
    GROUP = "group"
    HTTP = "http"
    NETWORK = "network"

    def __str__(self) -> str:
        return str(self.value)
