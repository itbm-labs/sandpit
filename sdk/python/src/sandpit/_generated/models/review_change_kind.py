from enum import StrEnum


class ReviewChangeKind(StrEnum):
    REVIEW_CHANGE_KIND_ADDED = "added"
    REVIEW_CHANGE_KIND_DELETED = "deleted"
    REVIEW_CHANGE_KIND_MODIFIED = "modified"
    REVIEW_CHANGE_KIND_TYPE_CHANGED = "type_changed"

    def __str__(self) -> str:
        return str(self.value)
