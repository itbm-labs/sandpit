from enum import StrEnum


class PolicyRuleKitPhase(StrEnum):
    POLICY_RULE_KIT_PHASE_INSTALL = "install"
    POLICY_RULE_KIT_PHASE_RUNTIME = "runtime"

    def __str__(self) -> str:
        return str(self.value)
