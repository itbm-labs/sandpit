from enum import StrEnum


class CredentialSandboxRestart(StrEnum):
    CREDENTIAL_RESTART_AGENT = "agent"
    CREDENTIAL_RESTART_NONE = "none"
    CREDENTIAL_RESTART_SANDBOX = "sandbox"

    def __str__(self) -> str:
        return str(self.value)
