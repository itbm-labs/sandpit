from enum import StrEnum


class ReviewSideType(StrEnum):
    REVIEW_SIDE_TYPE_DIR = "dir"
    REVIEW_SIDE_TYPE_FILE = "file"
    REVIEW_SIDE_TYPE_OTHER = "other"
    REVIEW_SIDE_TYPE_SYMLINK = "symlink"

    def __str__(self) -> str:
        return str(self.value)
