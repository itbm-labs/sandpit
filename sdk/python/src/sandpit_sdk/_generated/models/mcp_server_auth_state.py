from enum import StrEnum


class McpServerAuthState(StrEnum):
    MCP_SERVER_AUTH_STATE_LOGIN_EXPIRED = "login_expired"
    MCP_SERVER_AUTH_STATE_LOGIN_NEEDED = "login_needed"
    MCP_SERVER_AUTH_STATE_MISSING = "missing"
    MCP_SERVER_AUTH_STATE_NONE = "none"
    MCP_SERVER_AUTH_STATE_OAUTH = "oauth"
    MCP_SERVER_AUTH_STATE_SECRET = "secret"

    def __str__(self) -> str:
        return str(self.value)
