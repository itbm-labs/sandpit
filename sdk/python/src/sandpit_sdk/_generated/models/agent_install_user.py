from enum import StrEnum


class AgentInstallUser(StrEnum):
    AGENT_INSTALL_USER_AGENT = "agent"
    AGENT_INSTALL_USER_ROOT = "root"

    def __str__(self) -> str:
        return str(self.value)
