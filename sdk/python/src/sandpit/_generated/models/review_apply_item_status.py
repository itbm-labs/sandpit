from enum import StrEnum


class ReviewApplyItemStatus(StrEnum):
    REVIEW_APPLY_ITEM_STATUS_APPLIED = "applied"
    REVIEW_APPLY_ITEM_STATUS_CONFLICT = "conflict"
    REVIEW_APPLY_ITEM_STATUS_PLANNED = "planned"
    REVIEW_APPLY_ITEM_STATUS_REFUSED = "refused"
    REVIEW_APPLY_ITEM_STATUS_SKIPPED = "skipped"

    def __str__(self) -> str:
        return str(self.value)
