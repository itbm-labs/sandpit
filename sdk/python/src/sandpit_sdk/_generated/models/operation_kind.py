from enum import StrEnum


class OperationKind(StrEnum):
    AGENT_UPDATE = "agent.update"
    BUILDER_RELEASE = "builder.release"
    KIT_PULL = "kit.pull"
    MCP_LOGIN = "mcp.login"
    SANDBOX_CREATE = "sandbox.create"
    SANDBOX_IMPORT = "sandbox.import"
    SANDBOX_RECREATE = "sandbox.recreate"
    SANDBOX_REMOVE = "sandbox.remove"
    SANDBOX_RESTART = "sandbox.restart"
    SANDBOX_START = "sandbox.start"
    SANDBOX_STOP = "sandbox.stop"
    SECRET_LOGIN = "secret.login"
    TEMPLATE_IMPORT = "template.import"
    TEMPLATE_PULL = "template.pull"
    TEMPLATE_PUSH = "template.push"
    TEMPLATE_SAVE = "template.save"

    def __str__(self) -> str:
        return str(self.value)
