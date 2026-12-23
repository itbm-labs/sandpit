from enum import StrEnum


class ApprovalAnswerScope(StrEnum):
    ALWAYS = "always"
    ONCE = "once"
    SANDBOX = "sandbox"

    def __str__(self) -> str:
        return str(self.value)
