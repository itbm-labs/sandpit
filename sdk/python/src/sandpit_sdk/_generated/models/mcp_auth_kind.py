from enum import StrEnum


class McpAuthKind(StrEnum):
    MCP_AUTH_KIND_BASIC_PASSWORD = "basic-password"
    MCP_AUTH_KIND_BEARER = "bearer"
    MCP_AUTH_KIND_HEADER = "header"

    def __str__(self) -> str:
        return str(self.value)
