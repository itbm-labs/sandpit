from enum import StrEnum


class OrgPolicyMode(StrEnum):
    ORG_POLICY_MODE_CLOSED = "closed"
    ORG_POLICY_MODE_OPEN = "open"

    def __str__(self) -> str:
        return str(self.value)
