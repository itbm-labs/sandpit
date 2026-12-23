from enum import StrEnum


class GetPolicyLogOcsfDecision(StrEnum):
    GET_POLICY_LOG_OCSF_PARAMS_DECISION_ALLOW = "allow"
    GET_POLICY_LOG_OCSF_PARAMS_DECISION_DENY = "deny"

    def __str__(self) -> str:
        return str(self.value)
