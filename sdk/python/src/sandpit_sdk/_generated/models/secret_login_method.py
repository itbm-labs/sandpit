from enum import StrEnum


class SecretLoginMethod(StrEnum):
    SECRET_LOGIN_METHOD_BROWSER = "browser"
    SECRET_LOGIN_METHOD_DEVICE = "device"
    SECRET_LOGIN_METHOD_MANUAL = "manual"

    def __str__(self) -> str:
        return str(self.value)
