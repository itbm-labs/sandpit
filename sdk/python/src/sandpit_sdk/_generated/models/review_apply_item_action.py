from enum import StrEnum


class ReviewApplyItemAction(StrEnum):
    REVIEW_APPLY_ITEM_ACTION_CHMOD = "chmod"
    REVIEW_APPLY_ITEM_ACTION_DELETE = "delete"
    REVIEW_APPLY_ITEM_ACTION_DISCARD = "discard"
    REVIEW_APPLY_ITEM_ACTION_MERGE = "merge"
    REVIEW_APPLY_ITEM_ACTION_MKDIR = "mkdir"
    REVIEW_APPLY_ITEM_ACTION_SYMLINK = "symlink"
    REVIEW_APPLY_ITEM_ACTION_WRITE = "write"

    def __str__(self) -> str:
        return str(self.value)
