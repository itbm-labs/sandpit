from enum import StrEnum


class PolicyRuleCreateSource(StrEnum):
    POLICY_RULE_CREATE_SOURCE_ENV = "env"
    POLICY_RULE_CREATE_SOURCE_USER = "user"

    def __str__(self) -> str:
        return str(self.value)
