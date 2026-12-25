from enum import StrEnum


class AgentState(StrEnum):
    AGENT_STATE_FAILED = "failed"
    AGENT_STATE_FINISHED = "finished"
    AGENT_STATE_IDLE = "idle"
    AGENT_STATE_STARTING = "starting"
    AGENT_STATE_WAITING_INPUT = "waiting-input"
    AGENT_STATE_WAITING_PERMISSION = "waiting-permission"
    AGENT_STATE_WORKING = "working"

    def __str__(self) -> str:
        return str(self.value)
