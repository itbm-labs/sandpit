from enum import StrEnum


class TokenScope(StrEnum):
    TOKEN_SCOPE_ADMIN = "admin"
    TOKEN_SCOPE_READ = "read"
    TOKEN_SCOPE_RUN = "run"

    def __str__(self) -> str:
        return str(self.value)
