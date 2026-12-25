from enum import StrEnum


class RuleKind(StrEnum):
    HTTP = "http"
    NETWORK = "network"

    def __str__(self) -> str:
        return str(self.value)
