from enum import StrEnum


class PackageCacheScope(StrEnum):
    PACKAGE_CACHE_SCOPE_ALL = "all"
    PACKAGE_CACHE_SCOPE_PROJECT = "project"

    def __str__(self) -> str:
        return str(self.value)
