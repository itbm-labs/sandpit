from enum import StrEnum


class GetDaemonProfileKind(StrEnum):
    PROFILE_CPU = "cpu"
    PROFILE_GOROUTINE = "goroutine"
    PROFILE_HEAP = "heap"

    def __str__(self) -> str:
        return str(self.value)
