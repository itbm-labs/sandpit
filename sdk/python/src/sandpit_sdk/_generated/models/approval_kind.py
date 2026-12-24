from enum import StrEnum


class ApprovalKind(StrEnum):
    APPROVAL_KIND_BROWSER = "browser"
    APPROVAL_KIND_KIT = "kit"
    APPROVAL_KIND_NETWORK = "network"
    APPROVAL_KIND_SSH_SIGN = "ssh-sign"

    def __str__(self) -> str:
        return str(self.value)
