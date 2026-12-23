from enum import StrEnum


class McpTransport(StrEnum):
    MCP_TRANSPORT_HTTP = "http"
    MCP_TRANSPORT_SSE = "sse"
    MCP_TRANSPORT_STDIO = "stdio"

    def __str__(self) -> str:
        return str(self.value)
