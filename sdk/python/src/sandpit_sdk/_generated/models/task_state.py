from enum import StrEnum


class TaskState(StrEnum):
    TASK_STATE_CHECKING = "checking"
    TASK_STATE_FAILED = "failed"
    TASK_STATE_QUEUED = "queued"
    TASK_STATE_RUNNING = "running"
    TASK_STATE_SAVING = "saving"
    TASK_STATE_STARTING = "starting"
    TASK_STATE_STOPPED = "stopped"
    TASK_STATE_SUCCEEDED = "succeeded"

    def __str__(self) -> str:
        return str(self.value)
