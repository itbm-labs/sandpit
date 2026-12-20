from enum import StrEnum


class McpServerStatusState(StrEnum):
    MCP_SERVER_STATUS_STATE_DENIED = "denied"
    MCP_SERVER_STATUS_STATE_DISABLED = "disabled"
    MCP_SERVER_STATUS_STATE_FAILED = "failed"
    MCP_SERVER_STATUS_STATE_NEEDS_APPROVAL = "needs_approval"
    MCP_SERVER_STATUS_STATE_NEEDS_LOGIN = "needs_login"
    MCP_SERVER_STATUS_STATE_READY = "ready"
    MCP_SERVER_STATUS_STATE_STARTING = "starting"
    MCP_SERVER_STATUS_STATE_STOPPED = "stopped"

    def __str__(self) -> str:
        return str(self.value)
