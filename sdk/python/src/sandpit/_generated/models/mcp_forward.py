from enum import StrEnum


class McpForward(StrEnum):
    MCP_FORWARD_ELICITATION = "elicitation"
    MCP_FORWARD_SAMPLING = "sampling"

    def __str__(self) -> str:
        return str(self.value)
