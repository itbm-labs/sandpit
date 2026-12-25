from enum import StrEnum


class PortProtocol(StrEnum):
    TCP = "tcp"

    def __str__(self) -> str:
        return str(self.value)
