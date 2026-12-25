from enum import StrEnum


class McpServerResultState(StrEnum):
    MCP_SERVER_RESULT_STATE_DENIED = "denied"
    MCP_SERVER_RESULT_STATE_FAILED = "failed"
    MCP_SERVER_RESULT_STATE_NEEDS_LOGIN = "needs_login"
    MCP_SERVER_RESULT_STATE_READY = "ready"
    MCP_SERVER_RESULT_STATE_STARTING = "starting"
    MCP_SERVER_RESULT_STATE_STOPPED = "stopped"

    def __str__(self) -> str:
        return str(self.value)
