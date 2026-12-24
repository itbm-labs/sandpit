from enum import StrEnum


class SandboxState(StrEnum):
    CREATING = "creating"
    ERROR = "error"
    REMOVING = "removing"
    RUNNING = "running"
    STARTING = "starting"
    STOPPED = "stopped"
    STOPPING = "stopping"

    def __str__(self) -> str:
        return str(self.value)
