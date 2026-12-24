from enum import StrEnum


class McpLoginRequestMethod(StrEnum):
    MCP_LOGIN_REQUEST_METHOD_BROWSER = "browser"
    MCP_LOGIN_REQUEST_METHOD_MANUAL = "manual"

    def __str__(self) -> str:
        return str(self.value)
