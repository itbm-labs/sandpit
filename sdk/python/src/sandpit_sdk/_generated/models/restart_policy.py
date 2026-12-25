from enum import StrEnum


class RestartPolicy(StrEnum):
    RESTART_NO = "no"
    RESTART_UNLESS_STOPPED = "unless-stopped"

    def __str__(self) -> str:
        return str(self.value)
