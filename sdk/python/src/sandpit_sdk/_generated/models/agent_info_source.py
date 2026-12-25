from enum import StrEnum


class AgentInfoSource(StrEnum):
    AGENT_SOURCE_BUILTIN = "builtin"
    AGENT_SOURCE_USER = "user"

    def __str__(self) -> str:
        return str(self.value)
