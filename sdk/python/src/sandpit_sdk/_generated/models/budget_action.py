from enum import StrEnum


class BudgetAction(StrEnum):
    BUDGET_ACTION_ALERT = "alert"
    BUDGET_ACTION_BLOCK = "block"

    def __str__(self) -> str:
        return str(self.value)
