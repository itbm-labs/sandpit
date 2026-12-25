from enum import StrEnum


class SandboxHelperKind(StrEnum):
    SANDBOX_HELPER_KIND_BUILD = "build"
    SANDBOX_HELPER_KIND_MCP = "mcp"

    def __str__(self) -> str:
        return str(self.value)
