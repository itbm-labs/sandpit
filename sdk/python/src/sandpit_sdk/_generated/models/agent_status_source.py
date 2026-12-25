from enum import StrEnum


class AgentStatusSource(StrEnum):
    AGENT_STATUS_SOURCE_HOOK = "hook"
    AGENT_STATUS_SOURCE_OUTPUT = "output"
    AGENT_STATUS_SOURCE_PROCESS = "process"
    AGENT_STATUS_SOURCE_TERMINAL = "terminal"

    def __str__(self) -> str:
        return str(self.value)
