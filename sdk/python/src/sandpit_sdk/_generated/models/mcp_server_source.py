from enum import StrEnum


class McpServerSource(StrEnum):
    MCP_SERVER_SOURCE_ENV = "env"
    MCP_SERVER_SOURCE_USER = "user"

    def __str__(self) -> str:
        return str(self.value)
