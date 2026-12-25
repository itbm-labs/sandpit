from enum import StrEnum


class BudgetStatusSource(StrEnum):
    SANDBOX = "sandbox"
    SETTINGS = "settings"

    def __str__(self) -> str:
        return str(self.value)
