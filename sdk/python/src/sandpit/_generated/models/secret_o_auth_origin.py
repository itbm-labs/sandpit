from enum import StrEnum


class SecretOAuthOrigin(StrEnum):
    SECRET_O_AUTH_ORIGIN_HOST = "host"
    SECRET_O_AUTH_ORIGIN_SANDBOX = "sandbox"

    def __str__(self) -> str:
        return str(self.value)
