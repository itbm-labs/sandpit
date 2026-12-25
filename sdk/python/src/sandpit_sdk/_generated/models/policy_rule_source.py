from enum import StrEnum


class PolicyRuleSource(StrEnum):
    APPROVAL = "approval"
    ENV = "env"
    KIT = "kit"
    ORG = "org"
    PRESET = "preset"
    TEMPLATE = "template"
    USER = "user"

    def __str__(self) -> str:
        return str(self.value)
