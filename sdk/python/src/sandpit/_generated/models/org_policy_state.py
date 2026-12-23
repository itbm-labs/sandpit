from enum import StrEnum


class OrgPolicyState(StrEnum):
    ORG_POLICY_STATE_ACTIVE = "active"
    ORG_POLICY_STATE_EXPIRED = "expired"
    ORG_POLICY_STATE_INVALID = "invalid"
    ORG_POLICY_STATE_NONE = "none"

    def __str__(self) -> str:
        return str(self.value)
