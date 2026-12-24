from enum import StrEnum


class SecretKind(StrEnum):
    CUSTOM = "custom"
    SERVICE = "service"

    def __str__(self) -> str:
        return str(self.value)
