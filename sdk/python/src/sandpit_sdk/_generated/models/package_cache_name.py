from enum import StrEnum


class PackageCacheName(StrEnum):
    PACKAGE_CACHE_CARGO = "cargo"
    PACKAGE_CACHE_GO = "go"
    PACKAGE_CACHE_GRADLE = "gradle"
    PACKAGE_CACHE_MAVEN = "maven"
    PACKAGE_CACHE_NPM = "npm"
    PACKAGE_CACHE_PIP = "pip"
    PACKAGE_CACHE_UV = "uv"

    def __str__(self) -> str:
        return str(self.value)
